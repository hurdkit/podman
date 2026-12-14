//go:build hurd

package buildah

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/docker/go-units"
	"github.com/opencontainers/runtime-spec/specs-go"
	"github.com/opencontainers/runtime-tools/generate"
	"github.com/sirupsen/logrus"
	"go.podman.io/buildah/bind"
	"go.podman.io/buildah/copier"
	"go.podman.io/buildah/define"
	"go.podman.io/buildah/internal"
	"go.podman.io/buildah/internal/tmpdir"
	"go.podman.io/buildah/pkg/overlay"
	"go.podman.io/buildah/pkg/parse"
	butil "go.podman.io/buildah/pkg/util"
	"go.podman.io/buildah/util"
	"go.podman.io/storage/pkg/ioutils"
	"golang.org/x/sys/unix"
	"go.podman.io/common/libnetwork/etchosts"
	"go.podman.io/common/libnetwork/resolvconf"
	nettypes "go.podman.io/common/libnetwork/types"
	netUtil "go.podman.io/common/libnetwork/util"
	"go.podman.io/common/pkg/config"
	"go.podman.io/image/v5/types"
	"go.podman.io/storage/pkg/idtools"
	"go.podman.io/storage/pkg/lockfile"
	"go.podman.io/storage/pkg/stringid"
)

// Hurd has no procctl(2); child-process reaping for the runtime
// subproc is handled by the reexec parent in run_common.go.
// setChildProcess is therefore a no-op on Hurd.
func setChildProcess() error {
	return nil
}

// setPdeathsig sets a parent-death signal for the process. Hurd's
// SysProcAttr has no Pdeathsig field (no parent-death signal
// substrate); the runtime subproc is reaped by its reexec parent
// in run_common.go instead, so this is a no-op on Hurd.
func setPdeathsig(cmd *exec.Cmd) {}

// RunContext runs the specified command in the container's root filesystem.
func (b *Builder) RunContext(ctx context.Context, command []string, options RunOptions) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	var runArtifacts *runMountArtifacts
	if len(options.ExternalImageMounts) > 0 {
		defer func() {
			if runArtifacts == nil {
				// we didn't add ExternalImageMounts to the
				// list of images that we're going to unmount
				// yet and make a deferred call that cleans
				// them up, but the caller is expecting us to
				// unmount these for them because we offered to
				for _, image := range options.ExternalImageMounts {
					if _, err := b.store.UnmountImage(image, false); err != nil {
						logrus.Debugf("umounting image %q: %v", image, err)
					}
				}
			}
		}()
	}

	p, err := os.MkdirTemp(tmpdir.GetTempDir(), define.Package)
	if err != nil {
		return err
	}
	// On some hosts like AH, /tmp is a symlink and we need an
	// absolute path.
	path, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	logrus.Debugf("using %q to hold bundle data", path)
	defer func() {
		if err2 := os.RemoveAll(path); err2 != nil {
			logrus.Errorf("error removing %q: %v", path, err2)
		}
	}()

	gp, err := generate.New("linux")
	if err != nil {
		return fmt.Errorf("generating new 'linux' runtime spec: %w", err)
	}
	g := &gp

	isolation := options.Isolation
	if isolation == IsolationDefault {
		isolation = b.Isolation
		if isolation == IsolationDefault {
			isolation, err = parse.IsolationOption("")
			if err != nil {
				logrus.Debugf("got %v while trying to determine default isolation, guessing OCI", err)
				isolation = IsolationOCI
			} else if isolation == IsolationDefault {
				isolation = IsolationOCI
			}
		}
	}
	if err := checkAndOverrideIsolationOptions(isolation, &options); err != nil {
		return err
	}

	// Pass a fixed environment to match docker build because passing the whole containers.conf instead would cause
	// subtle and hard-to-debug differences. Proxy variables are the exception, as they are read from containers.conf in configureEnvironment.
	if err := b.configureEnvironment(g, options, []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}); err != nil {
		return err
	}

	if b.CommonBuildOpts == nil {
		return fmt.Errorf("invalid format on container you must recreate the container")
	}

	if err := addCommonOptsToSpec(b.CommonBuildOpts, g); err != nil {
		return err
	}

	workDir := b.WorkDir()
	if options.WorkingDir != "" {
		g.SetProcessCwd(options.WorkingDir)
		workDir = options.WorkingDir
	} else if b.WorkDir() != "" {
		g.SetProcessCwd(b.WorkDir())
		workDir = b.WorkDir()
	}
	if workDir == "" {
		workDir = string(os.PathSeparator)
	}
	mountPoint, err := b.Mount(b.MountLabel)
	if err != nil {
		return fmt.Errorf("mounting container %q: %w", b.ContainerID, err)
	}
	defer func() {
		if err := b.Unmount(); err != nil {
			logrus.Errorf("error unmounting container: %v", err)
		}
	}()
	g.SetRootPath(mountPoint)
	if len(command) > 0 {
		command = runLookupPath(g, command)
		g.SetProcessArgs(command)
	} else {
		g.SetProcessArgs(nil)
	}

	setupTerminal(g, options.Terminal, options.TerminalSize)

	configureNetwork, _, err := b.configureNamespaces(g, &options)
	if err != nil {
		return err
	}

	containerName := Package + "-" + filepath.Base(path)
	// Hurd has no vnet jails; networking for build RUN steps is
	// host-only (configureNetwork is forced false below).

	// homeDir is only consumed by the chroot runner, which Hurd
	// does not implement (see IsolationChroot below).
	_, err = b.configureUIDGID(g, mountPoint, options)
	if err != nil {
		return err
	}

	// Now grab the spec from the generator.  Set the generator to nil so that future contributors
	// will quickly be able to tell that they're supposed to be modifying the spec directly from here.
	spec := g.Config
	g = nil

	// Hurd has no Linux namespaces; strip them (and cgroup/device
	// restrictions that presuppose them) from the generated spec,
	// mirroring libpod's Hurd spec twins. runsc/machtrap handles
	// the remaining mounts as no-ops. Without this the spec's
	// pid/network/ipc/uts/mount namespaces make sandbox setup
	// fail on Hurd.
	if spec.Linux != nil {
		spec.Linux.Namespaces = nil
		spec.Linux.CgroupsPath = ""
		spec.Linux.Resources = nil
	}
	// Reduce spec mounts to the essentials runsc/machtrap serves
	// reliably on Hurd. The linux generator adds dev/sys/mqueue/
	// devpts/shm mounts; each is a gofer RPC and several hang or
	// fail sandbox setup on Hurd (verified: minimal /proc-only
	// spec runs the identical RUN command cleanly). Bind mounts
	// from setupMounts (secrets/runmounts) are appended later by
	// RunContext and preserved here -- only generator defaults
	// added before this point are filtered, by destination.
	{
		keep := map[string]bool{"/proc": true}
		filtered := spec.Mounts[:0]
		for _, m := range spec.Mounts {
			if keep[m.Destination] {
				filtered = append(filtered, m)
			}
		}
		spec.Mounts = filtered
	}

	// Set the seccomp configuration using the specified profile name.  Some syscalls are
	// allowed if certain capabilities are to be granted (example: CAP_SYS_CHROOT and chroot),
	// so we sorted out the capabilities lists first.
	if err = setupSeccomp(spec, b.CommonBuildOpts.SeccompProfilePath); err != nil {
		return err
	}

	uid, gid := spec.Process.User.UID, spec.Process.User.GID
	idPair := &idtools.IDPair{UID: int(uid), GID: int(gid)}

	mode := os.FileMode(0o755)
	coptions := copier.MkdirOptions{
		ChownNew: idPair,
		ChmodNew: &mode,
	}
	if err := copier.MkdirContext(ctx, mountPoint, filepath.Join(mountPoint, spec.Process.Cwd), coptions); err != nil {
		return err
	}

	bindFiles := make(map[string]string)
	volumes := b.Volumes()

	// Figure out who owns files that will appear to be owned by UID/GID 0 in the container.
	rootUID, rootGID, err := util.GetHostRootIDs(spec)
	if err != nil {
		return err
	}
	rootIDPair := &idtools.IDPair{UID: int(rootUID), GID: int(rootGID)}

	hostsFile := ""
	if !options.NoHosts && !slices.Contains(volumes, config.DefaultHostsFile) && options.ConfigureNetwork != define.NetworkDisabled {
		hostsFile, err = b.createHostsFile(path, rootIDPair)
		if err != nil {
			return err
		}
		bindFiles[config.DefaultHostsFile] = hostsFile

		// Only add entries here if we do not have to setup network,
		// if we do we have to do it much later after the network setup.
		if !configureNetwork {
			var entries etchosts.HostEntries
			// add host entry for local ip when running in host network
			if spec.Hostname != "" {
				ip := netUtil.GetLocalIP()
				if ip != "" {
					entries = append(entries, etchosts.HostEntry{
						Names: []string{spec.Hostname},
						IP:    ip,
					})
				}
			}
			err = b.addHostsEntries(hostsFile, mountPoint, entries, nil, "")
			if err != nil {
				return err
			}
		}
	}

	resolvFile := ""
	if !slices.Contains(volumes, resolvconf.DefaultResolvConf) && options.ConfigureNetwork != define.NetworkDisabled && !(len(b.CommonBuildOpts.DNSServers) == 1 && strings.ToLower(b.CommonBuildOpts.DNSServers[0]) == "none") {
		resolvFile, err = b.createResolvConf(path, rootIDPair)
		if err != nil {
			return err
		}
		bindFiles[resolvconf.DefaultResolvConf] = resolvFile

		// Only add entries here if we do not have to do setup network,
		// if we do we have to do it much later after the network setup.
		if !configureNetwork {
			err = b.addResolvConfEntries(resolvFile, nil, spec, false, true)
			if err != nil {
				return err
			}
		}
	}

	runMountInfo := runMountInfo{
		WorkDir:          workDir,
		ContextDir:       options.ContextDir,
		Secrets:          options.Secrets,
		SSHSources:       options.SSHSources,
		StageMountPoints: options.StageMountPoints,
		SystemContext:    options.SystemContext,
	}

	runArtifacts, err = b.setupMounts(ctx, mountPoint, spec, path, options.Mounts, bindFiles, volumes, options.CompatBuiltinVolumes, b.CommonBuildOpts.Volumes, options.RunMounts, runMountInfo)
	if err != nil {
		return fmt.Errorf("resolving mountpoints for container %q: %w", b.ContainerID, err)
	}

	// following run was called from `buildah run`
	// and some images were mounted for this run
	// add them to cleanup artifacts
	if len(options.ExternalImageMounts) > 0 {
		runArtifacts.MountedImages = append(runArtifacts.MountedImages, options.ExternalImageMounts...)
	}

	defer func() {
		if err := b.cleanupRunMounts(runArtifacts); err != nil {
			options.Logger.Errorf("unable to cleanup run mounts %v", err)
		}
	}()

	// Create any mount points that we need that aren't already present in
	// the rootfs.
	createdMountTargets, err := b.createMountTargets(ctx, spec)
	if err != nil {
		return fmt.Errorf("ensuring mount targets for container %q: %w", b.ContainerID, err)
	}
	defer func() {
		// Attempt to clean up mount targets for the sake of builds
		// that don't commit and rebase at each step, and people using
		// `buildah run` more than once, who don't expect empty mount
		// points to stick around.  They'll still get filtered out at
		// commit-time if another concurrent Run() is keeping something
		// busy.
		if _, err := copier.ConditionalRemoveContext(ctx, mountPoint, mountPoint, copier.ConditionalRemoveOptions{
			UIDMap: b.store.UIDMap(),
			GIDMap: b.store.GIDMap(),
			Paths:  createdMountTargets,
		}); err != nil {
			options.Logger.Errorf("unable to cleanup run mount targets %v", err)
		}
	}()

	switch isolation {
	case IsolationOCI:
		var moreCreateArgs []string
		if options.NoPivot {
			moreCreateArgs = []string{"--no-pivot"}
		} else {
			moreCreateArgs = nil
		}
		err = b.runUsingRuntimeInProcessHurd(ctx, options, moreCreateArgs, spec, path, containerName)
	case IsolationChroot:
		// Buildah's chroot runner is unported on Hurd (it needs
		// pivot_root/chroot plumbing buildah's Linux runner owns);
		// OCI isolation through runsc/machtrap is the supported
		// build path on Hurd.
		err = errors.New("chroot isolation is not supported on hurd; use --isolation=oci")
	default:
		err = errors.New("don't know how to run this command")
	}
	return checkExitCodeError(err, options.ValidExitCodes)
}

// runUsingRuntimeInProcessHurd runs the OCI runtime directly in
// this process instead of via buildah's reexec subproc.
//
// The subproc layer exists on Linux to isolate mount-namespace
// and child-reaping setup (setChildProcess) in a disposable
// child. On Hurd both are no-ops (no mount namespaces;
// setChildProcess is a stub), and the extra exec hop corrupts
// stdio FDs in the donation chain to the sentry (guest RUN
// steps exit 1 with no output through the subproc, while the
// identical direct runsc lifecycle works). With networking
// forced off on Hurd (configureNetwork is always false), the
// create/start sync pipes the subproc protocol uses are never
// touched, so runUsingRuntime can run in-process with nil
// pipes. Signal handling and child reaping are provided by
// runUsingRuntime itself.
func (b *Builder) runUsingRuntimeInProcessHurd(ctx context.Context, options RunOptions, moreCreateArgs []string, spec *specs.Spec, bundlePath, containerName string) error {
	ociRuntime := options.Runtime
	if ociRuntime == "" {
		ociRuntime = util.Runtime()
	}
	if localRuntime := util.FindLocalRuntime(ociRuntime); localRuntime != "" {
		ociRuntime = localRuntime
	}
	options.Runtime = ociRuntime

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	wstatus, err := runUsingRuntimeHurd(ctx, options, moreCreateArgs, spec, bundlePath, containerName)
	if err != nil {
		return err
	}
	if wstatus.Exited() {
		if code := wstatus.ExitStatus(); code != 0 {
			return fmt.Errorf("exit status %d", code)
		}
		return nil
	}
	if wstatus.Signaled() {
		return fmt.Errorf("container exited on %s", wstatus.Signal())
	}
	return fmt.Errorf("container exited with status %d", wstatus)
}

// runUsingRuntimeHurd is a Hurd fork of run_common.go's
// runUsingRuntime. Exit detection differs: the sandbox pid is
// not buildah's child on Hurd (no subreaper), so Wait4 returns
// ECHILD immediately and the shared loop's stopped flag fires
// while the container still runs (delete then fails 128 and
// fast guests race). Here exit is detected by polling container
// state and the status recovered via `runsc wait`, mirroring
// conmon-hurd's watcher. Stdio uses runMakeStdioPipe's FIFO FDs
// (path-opened, donation-safe). Networking is always off on
// Hurd, so the subproc sync pipes are unnecessary.

func runUsingRuntimeHurd(ctx context.Context, options RunOptions, moreCreateArgs []string, spec *specs.Spec, bundlePath, containerName string) (wstatus unix.WaitStatus, err error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	default:
	}

	if options.Logger == nil {
		options.Logger = logrus.StandardLogger()
	}

	// Lock the caller to a single OS-level thread.
	runtime.LockOSThread()
	defer reapStrays()

	// Set up bind mounts for things that a namespaced user might not be able to get to directly.
	unmountAll, err := bind.SetupIntermediateMountNamespace(spec, bundlePath)
	if unmountAll != nil {
		defer func() {
			if err := unmountAll(); err != nil {
				options.Logger.Error(err)
			}
		}()
	}
	if err != nil {
		return 1, err
	}

	// Write the runtime configuration.
	specbytes, err := json.Marshal(spec)
	if err != nil {
		return 1, fmt.Errorf("encoding configuration %#v as json: %w", spec, err)
	}
	if err = ioutils.AtomicWriteFile(filepath.Join(bundlePath, "config.json"), specbytes, 0o600); err != nil {
		return 1, fmt.Errorf("storing runtime configuration: %w", err)
	}

	logrus.Debugf("config = %v", string(specbytes))

	runtime := options.Runtime

	// Default to just passing down our stdio.
	getCreateStdio := func() (io.ReadCloser, io.WriteCloser, io.WriteCloser) {
		return os.Stdin, os.Stdout, os.Stderr
	}

	// Hurd FIFO stdio state (copyPipes path only): named FIFOs in
	// the bundle, opened by path by a mediating shell -- the
	// pattern proven to survive the runsc->sentry donation chain
	// on Hurd (see conmon-hurd). Parent ends are collected from
	// blocking-open goroutines after the shell starts.
	var hurdFIFO struct {
		stdinPath, stdoutPath, stderrPath string
		stdinW, stdoutR, stderrR          *os.File
		collected                         bool
	}

	// Figure out how we're doing stdio handling, and create pipes and sockets.
	var stdio sync.WaitGroup
	var consoleListener *net.UnixListener
	var errorFds, closeBeforeReadingErrorFds []int
	stdioPipe := make([][]int, 3)
	copyConsole := false
	copyPipes := false
	finishCopy := make([]int, 2)
	if err = unix.Pipe(finishCopy); err != nil {
		return 1, fmt.Errorf("creating pipe for notifying to stop stdio: %w", err)
	}
	finishedCopy := make(chan struct{}, 1)
	var pargs []string
	if spec.Process != nil {
		pargs = spec.Process.Args
		if spec.Process.Terminal {
			copyConsole = true
			// Create a listening socket for accepting the container's terminal's PTY master.
			socketPath := filepath.Join(bundlePath, "console.sock")
			consoleListener, err = net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
			if err != nil {
				return 1, fmt.Errorf("creating socket %q to receive terminal descriptor: %w", consoleListener.Addr(), err)
			}
			// Add console socket arguments.
			moreCreateArgs = append(moreCreateArgs, "--console-socket", socketPath)
		} else {
			copyPipes = true
			// Figure out who should own the pipes.
			_, _, err := util.GetHostRootIDs(spec)
			if err != nil {
				return 1, err
			}
			// Hurd: named FIFOs in the bundle instead of anonymous
			// pipes (see runMakeStdioPipe rationale). The shell
			// opens the child ends by path at spawn; parent ends
			// are collected after Start below. stdioPipe slots
			// are filled with the parent ends once collected;
			// child-end slots get sacrificial dups (unused by
			// the copy loops, closed with the parent ends).
			hurdFIFO.stdinPath = filepath.Join(bundlePath, "stdio.stdin.fifo")
			hurdFIFO.stdoutPath = filepath.Join(bundlePath, "stdio.stdout.fifo")
			hurdFIFO.stderrPath = filepath.Join(bundlePath, "stdio.stderr.fifo")
			for _, fifoPath := range []string{hurdFIFO.stdinPath, hurdFIFO.stdoutPath, hurdFIFO.stderrPath} {
				_ = os.Remove(fifoPath)
				if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
					return 1, fmt.Errorf("creating stdio fifo %q: %w", fifoPath, err)
				}
			}
			// NOTE: do not call runMakeStdioPipe here (the shared
			// code above does): its tempdir FIFOs/FDs would be
			// overwritten by the collected bundle FIFO ends below
			// and leaked. stdioPipe is filled after collect;
			// errorFds are set there too. runLabelStdioPipes is a
			// no-op off Linux (selinux.go runtime check), and
			// labeling FIFO paths is handled by their 0600 mode.
			stdioPipe = make([][]int, 3)
			// Set stdio to our pipes.
			getCreateStdio = func() (io.ReadCloser, io.WriteCloser, io.WriteCloser) {
				stdin := os.NewFile(uintptr(stdioPipe[unix.Stdin][0]), "/dev/stdin")
				stdout := os.NewFile(uintptr(stdioPipe[unix.Stdout][1]), "/dev/stdout")
				stderr := os.NewFile(uintptr(stdioPipe[unix.Stderr][1]), "/dev/stderr")
				return stdin, stdout, stderr
			}
		}
	} else {
		if options.Quiet {
			// Discard stdout.
			getCreateStdio = func() (io.ReadCloser, io.WriteCloser, io.WriteCloser) {
				return os.Stdin, nil, os.Stderr
			}
		}
	}

	runtimeArgs := slices.Clone(options.Args)
	if options.CgroupManager == config.SystemdCgroupsManager {
		runtimeArgs = append(runtimeArgs, "--systemd-cgroup")
	}

	// Build the commands that we'll execute.
	pidFile := filepath.Join(bundlePath, "pid")
	args := append(append(append(runtimeArgs, "create", "--bundle", bundlePath, "--pid-file", pidFile), moreCreateArgs...), containerName)
	var stdin io.ReadCloser
	var stdout, stderr io.WriteCloser
	_ = stdin
	var create *exec.Cmd
	if copyPipes {
		// Hurd: spawn create through a shell with FIFO
		// redirections so the child ends are path-opened FIFO
		// FDs (donation-safe), mirroring conmon-hurd doCreate.
		quoted := make([]string, 0, len(args)+1)
		quoted = append(quoted, fmt.Sprintf("%q", runtime))
		for _, a := range args {
			quoted = append(quoted, fmt.Sprintf("%q", a))
		}
		script := fmt.Sprintf("exec %s < %q > %q 2> %q", strings.Join(quoted, " "), hurdFIFO.stdinPath, hurdFIFO.stdoutPath, hurdFIFO.stderrPath)
		create = exec.Command("/bin/sh", "-c", script)
	} else {
		create = exec.Command(runtime, args...)
	}
	setPdeathsig(create)
	create.Dir = bundlePath
	if !copyPipes {
		var rin io.ReadCloser
		var rout, rerr io.WriteCloser
		rin, rout, rerr = getCreateStdio()
		create.Stdin, create.Stdout, create.Stderr = rin, rout, rerr
		stdin, stdout, stderr = rin, rout, rerr
	}
	_ = stdout
	_ = stderr

	args = append(options.Args, "start", containerName)
	start := exec.Command(runtime, args...)
	setPdeathsig(start)
	start.Dir = bundlePath
	start.Stderr = os.Stderr

	kill := func(signal string) *exec.Cmd {
		args := append(options.Args, "kill", containerName)
		if signal != "" {
			args = append(args, signal)
		}
		kill := exec.Command(runtime, args...)
		kill.Dir = bundlePath
		kill.Stderr = os.Stderr
		return kill
	}

	args = append(options.Args, "delete", containerName)
	del := exec.Command(runtime, args...)
	del.Dir = bundlePath
	del.Stderr = os.Stderr

	// Actually create the container.
	logrus.Debugf("Running %q", create.Args)
	if copyPipes {
		// Blocking-open parent FIFO ends in goroutines (they
		// rendezvous with the shell's redirection opens), then
		// collect after Start with a bounded wait.
		type openRes struct {
			f   *os.File
			err error
		}
		openAsync := func(path string, flags int) <-chan openRes {
			ch := make(chan openRes, 1)
			go func() {
				f, err := os.OpenFile(path, flags, 0)
				ch <- openRes{f, err}
			}()
			return ch
		}
		stdinWCh := openAsync(hurdFIFO.stdinPath, os.O_WRONLY)
		stdoutRCh := openAsync(hurdFIFO.stdoutPath, os.O_RDONLY)
		stderrRCh := openAsync(hurdFIFO.stderrPath, os.O_RDONLY)
		if err := create.Start(); err != nil {
			return 1, fmt.Errorf("from %s creating container for %v: %w", runtime, pargs, err)
		}
		collect := func(ch <-chan openRes) (*os.File, error) {
			select {
			case r := <-ch:
				return r.f, r.err
			case <-time.After(30 * time.Second):
				return nil, fmt.Errorf("timed out opening stdio fifo")
			}
		}
		if hurdFIFO.stdinW, err = collect(stdinWCh); err == nil {
			hurdFIFO.stdoutR, err = collect(stdoutRCh)
		}
		if err == nil {
			hurdFIFO.stderrR, err = collect(stderrRCh)
		}
		if err != nil {
			_ = create.Wait()
			return 1, fmt.Errorf("from %s creating container for %v: opening stdio fifos: %w", runtime, pargs, err)
		}
		hurdFIFO.collected = true
		// Fill stdioPipe parent ends for runCopyStdio; child-end
		// slots get sacrificial dups (unused by copy loops).
		// Close parent ends, dups, and FIFO paths at return --
		// the copy loops are done by then (stdio.Wait above in
		// program order is below; defers run at function exit).
		var sacrificial []int
		dupOrSelf := func(f *os.File) int {
			if fd, derr := syscall.Dup(int(f.Fd())); derr == nil {
				sacrificial = append(sacrificial, fd)
				return fd
			}
			return int(f.Fd())
		}
		defer func() {
			for _, fd := range sacrificial {
				_ = syscall.Close(fd)
			}
			_ = hurdFIFO.stdinW.Close()
			_ = hurdFIFO.stdoutR.Close()
			_ = hurdFIFO.stderrR.Close()
			_ = os.Remove(hurdFIFO.stdinPath)
			_ = os.Remove(hurdFIFO.stdoutPath)
			_ = os.Remove(hurdFIFO.stderrPath)
		}()
		// stdioPipe[Stdin][0] is inherited by the container as its
		// stdin read end by shared code paths and must be a real
		// readable fd: a dup of the write-only stdinW gives EBADF
		// reads in runCopyStdio ("unable to read container stdin
		// data: bad file descriptor" per RUN). /dev/null reads EOF
		// immediately, which is the correct empty-stdin semantics;
		// the live stdin path is stdioPipe[Stdin][1] (stdinW).
		devNull, devNullErr := os.OpenFile("/dev/null", os.O_RDONLY, 0)
		stdinReadFd := dupOrSelf(hurdFIFO.stdinW)
		if devNullErr == nil {
			defer devNull.Close()
			stdinReadFd = int(devNull.Fd())
		}
		stdioPipe = [][]int{
			{stdinReadFd, int(hurdFIFO.stdinW.Fd())},
			{int(hurdFIFO.stdoutR.Fd()), dupOrSelf(hurdFIFO.stdoutR)},
			{int(hurdFIFO.stderrR.Fd()), dupOrSelf(hurdFIFO.stderrR)},
		}
		errorFds = []int{stdioPipe[unix.Stdout][0], stdioPipe[unix.Stderr][0]}
		closeBeforeReadingErrorFds = []int{stdioPipe[unix.Stdout][1], stdioPipe[unix.Stderr][1]}
		err = create.Wait()
	} else {
		err = create.Run()
	}
	if err != nil {
		return 1, fmt.Errorf("from %s creating container for %v: %s: %w", runtime, pargs, runCollectOutput(options.Logger, errorFds, closeBeforeReadingErrorFds), err)
	}
	defer func() {
		err2 := del.Run()
		if err2 != nil {
			// Hurd: sandbox may still be shutting down when the
			// fast guest exits; force-delete so a lingering
			// sandbox does not mask the RUN result.
			forceArgs := append(append([]string{}, options.Args...), "delete", "--force", containerName)
			forceDel := exec.Command(runtime, forceArgs...)
			forceDel.Dir = bundlePath
			forceDel.Stderr = os.Stderr
			_ = forceDel.Run()
			err2 = nil
		}
		if err2 != nil {
			if err == nil {
				err = fmt.Errorf("deleting container: %w", err2)
			} else {
				options.Logger.Infof("error from %s deleting container: %v", runtime, err2)
			}
		}
	}()

	// Make sure we read the container's exit status when it exits.
	pidValue, err := os.ReadFile(pidFile)
	if err != nil {
		return 1, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidValue)))
	if err != nil {
		return 1, fmt.Errorf("parsing pid %s as a number: %w", string(pidValue), err)
	}
	// Hurd: the sandbox pid is not our child (no subreaper), so
	// Wait4-based exit detection cannot work (ECHILD sets the old
	// stopped flag immediately and breaks the wait loop while the
	// container still runs). Exit is detected by polling `state`
	// below and the status is recovered via `runsc wait`, mirroring
	// conmon-hurd's watcher. `stopped` still coordinates cleanup.
	var stopped atomic.Uint32
	var reaping sync.WaitGroup

	if copyPipes && !hurdFIFO.collected {
		// We don't need the ends of the pipes that belong to the container.
		stdin.Close()
		if stdout != nil {
			stdout.Close()
		}
		stderr.Close()
	}
	// FIFO path: parent ends stay open for runCopyStdio (stdinW
	// is stdioPipe[Stdin][1]; stdoutR/stderrR are the [0] slots).
	// They are closed by process exit / copy-loop teardown.

	// Handle stdio for the container in the background.
	stdio.Add(1)
	go runCopyStdio(options.Logger, &stdio, copyPipes, stdioPipe, copyConsole, consoleListener, finishCopy, finishedCopy, spec)

	// Start the container.
	logrus.Debugf("Running %q", start.Args)
	err = start.Run()
	if err != nil {
		return 1, fmt.Errorf("from %s starting container: %w", runtime, err)
	}
	defer func() {
		if stopped.Load() == 0 {
			if err := kill("").Run(); err != nil {
				options.Logger.Infof("error from %s stopping container: %v", runtime, err)
			}
			stopped.Store(1)
		}
	}()

	// Wait for the container to exit.
	interrupted := make(chan os.Signal, 100)
	go func() {
		for range interrupted {
			if err := kill("SIGKILL").Run(); err != nil {
				logrus.Errorf("%v sending SIGKILL", err)
			}
		}
	}()
	signal.Notify(interrupted, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	for {
		now := time.Now()
		var state specs.State
		args = append(options.Args, "state", containerName)
		// Hurd: `runsc state` can block indefinitely against a
		// stopped sandbox (control-socket fallback). Bound each
		// poll; on timeout, treat a dead sandbox pid as stopped.
		pollCtx, pollCancel := context.WithTimeout(ctx, 15*time.Second)
		stat := exec.CommandContext(pollCtx, runtime, args...)
		stat.Dir = bundlePath
		stat.Stderr = os.Stderr
		stateOutput, err := stat.Output()
		pollCancel()
		if err != nil {
			if stopped.Load() != 0 || syscall.Kill(pid, 0) != nil {
				// container exited
				break
			}
			return 1, fmt.Errorf("reading container state from %s (got output: %q): %w", runtime, string(stateOutput), err)
		}
		if err = json.Unmarshal(stateOutput, &state); err != nil {
			return 1, fmt.Errorf("parsing container state %q from %s: %w", string(stateOutput), runtime, err)
		}
		switch state.Status {
		case specs.StateCreating, specs.StateCreated, specs.StateRunning:
			// all fine
		case specs.StateStopped:
			stopped.Store(1)
		default:
			return 1, fmt.Errorf("container status unexpectedly changed to %q", state.Status)
		}
		if stopped.Load() != 0 {
			break
		}
		select {
		case <-finishedCopy:
			stopped.Store(1)
		case <-time.After(time.Until(now.Add(100 * time.Millisecond))):
			continue
		}
		if stopped.Load() != 0 {
			break
		}
	}
	signal.Stop(interrupted)
	close(interrupted)

	// Close the writing end of the stop-handling-stdio notification pipe.
	unix.Close(finishCopy[1])
	// Wait for the stdio copy goroutine to flush, bounded: a
	// lingering sandbox holding FIFO write ends open (guest
	// exited but sandbox teardown stalls) must not hang the RUN
	// forever. Mirrors conmon-hurd's bounded shuttle drain.
	stdioDone := make(chan struct{})
	go func() {
		stdio.Wait()
		close(stdioDone)
	}()
	select {
	case <-stdioDone:
	case <-time.After(10 * time.Second):
	}

	// Recover the true exit status via `runsc wait`. The sandbox
	// may already be gone (fast guests): runsc's persisted
	// exitstatus fallback covers the non-parent case. Retry
	// while the sandbox pid is alive, mirroring conmon-hurd.
	{
		waitArgs := append(append([]string{}, options.Args...), "wait", containerName)
		deadline := time.Now().Add(30 * time.Minute)
		for {
			waitCmd := exec.CommandContext(ctx, runtime, waitArgs...)
			waitCmd.Dir = bundlePath
			out, werr := waitCmd.Output()
			if werr == nil {
				var res struct {
					ExitStatus int `json:"exitStatus"`
				}
				if jerr := json.Unmarshal(out, &res); jerr == nil {
					wstatus = unix.WaitStatus(res.ExitStatus << 8)
					break
				}
			}
			if syscall.Kill(pid, 0) != nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	_ = reaping

	return wstatus, nil
}


func addCommonOptsToSpec(commonOpts *define.CommonBuildOptions, g *generate.Generator) error {
	defaultContainerConfig, err := config.Default()
	if err != nil {
		return fmt.Errorf("failed to get container config: %w", err)
	}
	// Other process resource limits
	if err := addRlimits(commonOpts.Ulimit, g, defaultContainerConfig.Containers.DefaultUlimits.Get()); err != nil {
		return err
	}

	logrus.Debugf("Resources: %#v", commonOpts)
	return nil
}

// setupSpecialMountSpecChanges creates special mounts for depending
// on the namespaces - nothing yet for freebsd
func setupSpecialMountSpecChanges(spec *specs.Spec, shmSize string) ([]specs.Mount, error) {
	return spec.Mounts, nil
}

// If this succeeded, the caller would be expected to, after the command which
// uses the mount exits, clean up the overlay filesystem (if we returned one),
// unmount the mounted filesystem (if we provided the path to its mountpoint)
// and remove its mountpoint, unmount the image (if we mounted one), and
// release the lock (if we took one).
func (b *Builder) getCacheMount(ctx context.Context, sys *types.SystemContext, tokens []string, stageMountPoints map[string]internal.StageMountDetails, idMaps IDMaps, workDir, tmpDir string) (*specs.Mount, string, string, string, *lockfile.LockFile, error) {
	return nil, "", "", "", nil, errors.New("cache mounts not supported on freebsd")
}

func (b *Builder) runSetupVolumeMounts(mountLabel string, volumeMounts []string, optionMounts []specs.Mount, idMaps IDMaps) (mounts []specs.Mount, overlayDirs []string, Err error) {
	// Make sure the overlay directory is clean before running
	_, err := b.store.ContainerDirectory(b.ContainerID)
	if err != nil {
		return nil, nil, fmt.Errorf("looking up container directory for %s: %w", b.ContainerID, err)
	}

	parseMount := func(mountType, host, container string, options []string) (specs.Mount, error) {
		var foundrw, foundro, foundO bool
		var upperDir string
		for _, opt := range options {
			switch opt {
			case "rw":
				foundrw = true
			case "ro":
				foundro = true
			case "O":
				foundO = true
			}
			if strings.HasPrefix(opt, "upperdir") {
				splitOpt := strings.SplitN(opt, "=", 2)
				if len(splitOpt) > 1 {
					upperDir = splitOpt[1]
				}
			}
		}
		if !foundrw && !foundro {
			options = append(options, "rw")
		}
		if mountType == "bind" || mountType == "rbind" {
			mountType = "bind"
		}
		if foundO {
			containerDir, err := b.store.ContainerDirectory(b.ContainerID)
			if err != nil {
				return specs.Mount{}, err
			}

			contentDir, err := overlay.TempDir(containerDir, idMaps.rootUID, idMaps.rootGID)
			if err != nil {
				return specs.Mount{}, fmt.Errorf("failed to create TempDir in the %s directory: %w", containerDir, err)
			}

			overlayOpts := overlay.Options{
				RootUID:                idMaps.rootUID,
				RootGID:                idMaps.rootGID,
				UpperDirOptionFragment: upperDir,
				GraphOpts:              b.store.GraphOptions(),
			}

			overlayMount, err := overlay.MountWithOptions(contentDir, host, container, &overlayOpts)
			if err == nil {
				overlayDirs = append(overlayDirs, contentDir)
			}
			return overlayMount, err
		}
		return specs.Mount{
			Destination: container,
			Type:        mountType,
			Source:      host,
			Options:     options,
		}, nil
	}

	// Bind mount volumes specified for this particular Run() invocation
	for _, i := range optionMounts {
		logrus.Debugf("setting up mounted volume at %q", i.Destination)
		mount, err := parseMount(i.Type, i.Source, i.Destination, i.Options)
		if err != nil {
			return nil, nil, err
		}
		mounts = append(mounts, mount)
	}
	// Bind mount volumes given by the user when the container was created
	for _, i := range volumeMounts {
		var options []string
		spliti := strings.Split(i, ":")
		if len(spliti) > 2 {
			options = strings.Split(spliti[2], ",")
		}
		mount, err := parseMount("bind", spliti[0], spliti[1], options)
		if err != nil {
			return nil, nil, err
		}
		mounts = append(mounts, mount)
	}
	return mounts, overlayDirs, nil
}

func setupCapabilities(g *generate.Generator, defaultCapabilities, adds, drops []string) error {
	return nil
}

func (b *Builder) runConfigureNetwork(pid int, isolation define.Isolation, options RunOptions, networkString string, containerName string, hostnames []string) (func(), *netResult, error) {
	//if isolation == IsolationOCIRootless {
	//return setupRootlessNetwork(pid)
	//}

	var configureNetworks []string
	if len(networkString) > 0 {
		configureNetworks = strings.Split(networkString, ",")
	}

	if len(configureNetworks) == 0 {
		configureNetworks = []string{b.NetworkInterface.DefaultNetworkName()}
	}
	logrus.Debugf("configureNetworks: %v", configureNetworks)

	mynetns := containerName

	networks := make([]nettypes.NamedPerNetworkOptions, 0, len(configureNetworks))
	for i, network := range configureNetworks {
		networks = append(networks, nettypes.NamedPerNetworkOptions{
			Name: network,
			PerNetworkOptions: nettypes.PerNetworkOptions{
				InterfaceName: fmt.Sprintf("eth%d", i),
			},
		})
	}

	opts := nettypes.NetworkOptions{
		ContainerID:   containerName,
		ContainerName: containerName,
		Networks:      networks,
	}
	netStatus, err := b.NetworkInterface.Setup(mynetns, nettypes.SetupOptions{NetworkOptions: opts})
	if err != nil {
		return nil, nil, err
	}

	teardown := func() {
		err := b.NetworkInterface.Teardown(mynetns, nettypes.TeardownOptions{NetworkOptions: opts})
		if err != nil {
			logrus.Errorf("failed to cleanup network: %v", err)
		}
	}

	return teardown, netStatusToNetResult(netStatus, hostnames), nil
}

func setupNamespaces(g *generate.Generator, namespaceOptions define.NamespaceOptions, idmapOptions define.IDMappingOptions, policy define.NetworkConfigurationPolicy) (configureNetwork bool, networkString string, configureUTS bool, err error) {
	// GNU/Hurd has no mount/network/PID/UTS namespaces. Build RUN
	// steps execute through the OCI runtime (runsc/machtrap) with
	// namespace-free specs, mirroring libpod's Hurd twins: never
	// request network or UTS configuration here.
	return false, "", false, nil
}

func (b *Builder) configureNamespaces(g *generate.Generator, options *RunOptions) (bool, string, error) {
	defaultNamespaceOptions, err := DefaultNamespaceOptions()
	if err != nil {
		return false, "", err
	}

	namespaceOptions := defaultNamespaceOptions
	namespaceOptions.AddOrReplace(b.NamespaceOptions...)
	namespaceOptions.AddOrReplace(options.NamespaceOptions...)

	networkPolicy := options.ConfigureNetwork
	// Nothing was specified explicitly so network policy should be inherited from builder
	if networkPolicy == NetworkDefault {
		networkPolicy = b.ConfigureNetwork

		// If builder policy was NetworkDisabled and
		// we want to disable network for this run.
		// reset options.ConfigureNetwork to NetworkDisabled
		// since it will be treated as source of truth later.
		if networkPolicy == NetworkDisabled {
			options.ConfigureNetwork = networkPolicy
		}
	}

	configureNetwork, networkString, configureUTS, err := setupNamespaces(g, namespaceOptions, b.IDMappingOptions, networkPolicy)
	if err != nil {
		return false, "", err
	}

	if configureUTS {
		if options.Hostname != "" {
			g.SetHostname(options.Hostname)
		} else if b.Hostname() != "" {
			g.SetHostname(b.Hostname())
		} else {
			hostname := stringid.TruncateID(b.ContainerID)
			defConfig, err := config.Default()
			if err != nil {
				return false, "", fmt.Errorf("failed to get container config: %w", err)
			}
			if defConfig.Containers.ContainerNameAsHostName {
				if mapped := mapContainerNameToHostname(b.Container); mapped != "" {
					hostname = mapped
				}
			}
			g.SetHostname(hostname)
		}
	} else {
		g.SetHostname("")
	}

	found := false
	spec := g.Config
	for i := range spec.Process.Env {
		if strings.HasPrefix(spec.Process.Env[i], "HOSTNAME=") {
			found = true
			break
		}
	}
	if !found {
		spec.Process.Env = append(spec.Process.Env, fmt.Sprintf("HOSTNAME=%s", spec.Hostname))
	}

	return configureNetwork, networkString, nil
}

func runSetupBoundFiles(bundlePath string, bindFiles map[string]string) (mounts []specs.Mount) {
	for dest, src := range bindFiles {
		options := []string{}
		if strings.HasPrefix(src, bundlePath) {
			options = append(options, bind.NoBindOption)
		}
		mounts = append(mounts, specs.Mount{
			Source:      src,
			Destination: dest,
			Type:        "bind",
			Options:     options,
		})
	}
	return mounts
}

func addRlimits(ulimit []string, g *generate.Generator, defaultUlimits []string) error {
	var (
		ul  *units.Ulimit
		err error
	)

	ulimit = append(defaultUlimits, ulimit...)
	for _, u := range ulimit {
		if ul, err = butil.ParseUlimit(u); err != nil {
			return fmt.Errorf("ulimit option %q requires name=SOFT:HARD, failed to be parsed: %w", u, err)
		}

		g.AddProcessRlimits("RLIMIT_"+strings.ToUpper(ul.Name), uint64(ul.Hard), uint64(ul.Soft))
	}
	return nil
}

// Create pipes to use for relaying stdio.
//
// Hurd: anonymous pipe FDs lose write capability somewhere in
// the Go-exec -> runsc -> prewarmer -> sentry donation chain
// (guest writes fail EBADF; verified extensively for conmon
// stdio and reproduced here: build RUN steps exit 1 with no
// output). Path-opened FIFO FDs survive the same chain (the
// shell-redirection pattern). So instead of unix.Pipe, create
// named FIFOs in a temp dir and return FDs opened on them.
// Both ends are opened O_RDWR: opens never block, each end
// counts as a registered reader/writer with Hurd's fifo
// translator (a blocking O_RDONLY open by the parent before
// the child starts would deadlock, and a nonblocking O_RDONLY
// open does not register a reader). Copy loops terminate via
// the finishCopy signal, not EOF, so O_RDWR's lack of EOF is
// harmless. The temp dir is intentionally leaked per RUN
// (emptied FIFO names only; removed on next /tmp cleanup) --
// runMakeStdioPipe has no cleanup hook in buildah's API.
func runMakeStdioPipe(uid, gid int) ([][]int, error) {
	dir, err := os.MkdirTemp("", "buildah-hurd-stdio")
	if err != nil {
		return nil, fmt.Errorf("creating stdio fifo dir: %w", err)
	}
	names := []string{"stdin", "stdout", "stderr"}
	stdioPipe := make([][]int, 3)
	for i := range stdioPipe {
		stdioPipe[i] = make([]int, 2)
		fifoPath := filepath.Join(dir, names[i])
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			return nil, fmt.Errorf("creating stdio fifo %q: %w", fifoPath, err)
		}
		for j := range stdioPipe[i] {
			fd, err := syscall.Open(fifoPath, syscall.O_RDWR, 0)
			if err != nil {
				return nil, fmt.Errorf("opening stdio fifo %q: %w", fifoPath, err)
			}
			stdioPipe[i][j] = fd
		}
	}
	return stdioPipe, nil
}
