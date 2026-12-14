//go:build hurd

// Command conmon-hurd is a Go replacement for the C conmon binary,
// implementing exactly the CLI/protocol libpod drives through
// ConmonOCIRuntime (see libpod/oci_conmon_common.go and
// oci_conmon_exec_common.go). It exists because conmon (C, Linux
// pidfd/pty based) has no Hurd port, while its protocol — argv
// flags, JSON sync pipe, start-pipe nonce, exit files, framed
// attach socket — is small and well-defined.
//
// Modes:
//   - create (default, no -e): sync pipe delivers container pid,
//     start pipe gates runtime start. The parent exits after the
//     sync write (libpod's cmd.Wait() on conmon expects this; real
//     conmon forks a daemon child). The daemon child runs
//     `<runtime> wait` to learn the sandbox exit status, writes
//     exit files then, and shuttles stdio to the k8s log file and
//     to attach-socket clients.
//   - exec (-e --exec-attach --exec-process-spec F): attach pipe
//     delivers readiness, attach socket serves framed stdio
//     (byte 1=stdin, 2=stdout, 3=stderr per message, matching
//     conmon.c stdpipe_t), sync pipe delivers the exec pid after
//     the runtime reports it.
//
// The shim execs the real OCI runtime (`runsc create` /
// `runsc exec --process …`). Against the stub runsc, create
// succeeds in reaching it (error surfaced verbatim via sync pipe)
// and exec fails cleanly; against a real runsc (gVisor
// machtrap platform, Phase C) the same code paths run the
// sandbox. See stuff/hurd_plan.md §4.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const shimVersion = "conmon-hurd 0.2.0-dev (hurd/amd64)"

const (
	attachPipeStdin  = 1
	attachPipeStdout = 2
	attachPipeStderr = 3
)

type syncInfo struct {
	Data    int    `json:"data"`
	Message string `json:"message,omitempty"`
}

type createArgs struct {
	apiVersion      int
	containerID     string
	containerUUID   string
	runtime         string
	bundle          string
	pidFile         string
	name            string
	exitDir         string
	persistDir      string
	fullAttach      bool
	runtimeArgs     []string
	syslog          bool
	logLevel        string
	logDriver       string
	terminal        bool
	stdin           bool
	timeout         int
	noNewKeyring    bool
	conmonPidFile   string
	noPivot         bool
	exitCommand     string
	exitCommandArgs []string
	restore         string
	sdNotifySocket  string
	execMode        bool
	execProcessSpec string
	logTag          string
}

// watcherEnv marks the daemonized watcher child spawned by doCreate.
// The child is a re-exec of this binary with the original argv; see
// spawnWatcher.
const watcherEnv = "_CONMON_HURD_WATCHER"

// execEnv marks the daemonized exec child spawned by doExec. Libpod's
// ExecContainer calls execCmd.Wait() on the conmon parent before
// reading the sync pid, so the parent must exit once the exec
// process is spawned (mirroring the C conmon's fork model); the
// child continues the session and owns stdio forwarding.
const execEnv = "_CONMON_HURD_EXEC"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--version", "-v", "--help", "-h":
			fmt.Println(shimVersion)
			return
		}
	}
	if os.Getenv(execEnv) != "" {
		// Daemon exec child: spawned by doExec's parent with the
		// attach listener and sync pipe inherited via ExtraFiles.
		// No libpod pipes remain (parent closed its copies), so it
		// must not re-enter doExec's handshake.
		if err := runExecChild(os.Args[1:]); err != nil {
			fmt.Fprintf(os.Stderr, "conmon-hurd exec child: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if os.Getenv(watcherEnv) != "" {
		// Daemon watcher child: gets no sync/start pipes (they were
		// closed in the parent before this process was spawned), so
		// it must not re-enter doCreate's pipe handshake. It only
		// re-parses args and watches the container.
		if err := runWatcher(os.Args[1:]); err != nil {
			fmt.Fprintf(os.Stderr, "conmon-hurd watcher: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if err := run(os.Args[1:]); err != nil {
		// Sync-pipe errors are already reported to libpod via
		// the pipe; still mirror to stderr for humans tailing logs.
		fmt.Fprintf(os.Stderr, "conmon-hurd: %v\n", err)
		os.Exit(1)
	}
}

func run(argv []string) error {
	args, err := parseCreateArgs(argv)
	if err != nil {
		return err
	}
	if args.execMode {
		return doExec(args)
	}
	return doCreate(args)
}

func parseCreateArgs(argv []string) (*createArgs, error) {
	a := &createArgs{}
	fs := flag.NewFlagSet("conmon-hurd", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.IntVar(&a.apiVersion, "api-version", 0, "")
	fs.StringVar(&a.containerID, "c", "", "")
	fs.StringVar(&a.containerUUID, "u", "", "")
	fs.StringVar(&a.runtime, "r", "", "")
	fs.StringVar(&a.bundle, "b", "", "")
	fs.StringVar(&a.pidFile, "p", "", "")
	fs.StringVar(&a.name, "n", "", "")
	fs.StringVar(&a.exitDir, "exit-dir", "", "")
	fs.StringVar(&a.persistDir, "persist-dir", "", "")
	fs.BoolVar(&a.fullAttach, "full-attach", false, "")
	fs.BoolVar(&a.syslog, "syslog", false, "")
	fs.StringVar(&a.logLevel, "log-level", "", "")
	fs.StringVar(&a.logDriver, "l", "", "")
	fs.BoolVar(&a.terminal, "t", false, "")
	fs.BoolVar(&a.stdin, "i", false, "")
	fs.IntVar(&a.timeout, "timeout", 0, "")
	fs.BoolVar(&a.noNewKeyring, "no-new-keyring", false, "")
	fs.StringVar(&a.conmonPidFile, "conmon-pidfile", "", "")
	fs.BoolVar(&a.noPivot, "no-pivot", false, "")
	fs.StringVar(&a.exitCommand, "exit-command", "", "")
	fs.StringVar(&a.restore, "restore", "", "")
	fs.StringVar(&a.sdNotifySocket, "sdnotify-socket", "", "")
	fs.BoolVar(&a.execMode, "e", false, "")
	fs.Bool("exec-attach", false, "")
	fs.StringVar(&a.execProcessSpec, "exec-process-spec", "", "")
	fs.StringVar(&a.logTag, "log-tag", "", "")
	fs.Func("runtime-arg", "runtime args", func(s string) error { a.runtimeArgs = append(a.runtimeArgs, s); return nil })
	fs.Func("exit-command-arg", "exit command args", func(s string) error { a.exitCommandArgs = append(a.exitCommandArgs, s); return nil })
	fs.Func("runtime-opt", "runtime opts", func(string) error { return nil })
	fs.Func("log-label", "log labels", func(string) error { return nil })
	fs.Func("log-size-max", "log size max", func(string) error { return nil })
	fs.Func("log-max-files", "log max files", func(string) error { return nil })
	fs.Func("exit-delay", "exit delay", func(string) error { return nil })
	fs.Bool("log-rotate", false, "")
	fs.Bool("s", false, "")
	if err := fs.Parse(argv); err != nil {
		return nil, fmt.Errorf("parsing conmon args: %w", err)
	}
	if a.containerID == "" {
		return nil, fmt.Errorf("missing container ID (-c)")
	}
	if a.runtime == "" {
		return nil, fmt.Errorf("missing runtime (-r)")
	}
	if a.bundle == "" {
		return nil, fmt.Errorf("missing bundle (-b)")
	}
	return a, nil
}

// --- shared helpers ---

func envFD(name string) int {
	v := os.Getenv(name)
	if v == "" {
		return -1
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return -1
	}
	return n
}

// attachSocketPathFor mirrors libpod's Hurd attachSocketPath /
// execAttachSocketPath (libpod/oci_conmon_attach_hurd.go): /run/libpod/
// attach/<first-16-of-id>, exec sessions prefixed "exec-". Hurd
// sun_path is 108 bytes; bundle paths are ~130, so the socket cannot
// live in the bundle. Keep the two implementations in sync.
func attachSocketPathFor(id string, exec bool) string {
	if len(id) > 16 {
		id = id[:16]
	}
	if exec {
		id = "exec-" + id
	}
	return filepath.Join("/run/libpod/attach", id)
}

// sealInheritedFD marks an inherited pipe fd close-on-exec. Libpod
// passes the sync/start/attach pipes to conmon as ExtraFiles, which
// clears CLOEXEC in this process; without resealing, they leak into
// the runtime CLI and sentry spawns and shift gVisor's donation fd
// numbering (ExtraFiles are assumed to start at fd 3), corrupting
// guest stdio (writes fail EBADF).
func sealInheritedFD(f *os.File) {
	_, _ = syscall.Fcntl(int(f.Fd()), syscall.F_SETFD, syscall.FD_CLOEXEC)
}

// sealAllFDs marks every open fd >= 3 close-on-exec. The shim
// parent accumulates non-CLOEXEC fds (attach listener, FIFO ends,
// log files — Hurd Go runtime fds are not all CLOEXEC) which leak
// into runtime/sentry spawns and clobber donated stdio slots
// (verified by fd dump: fds 4,5,6,15,16,17 non-CLOEXEC at spawn).
// Call immediately before spawning the runtime CLI (and watcher).
func sealAllFDs() {
	sealed := 0
	for fd := 3; fd < 1024; fd++ {
		flags, err := syscall.Fcntl(fd, syscall.F_GETFD, 0)
		if err != nil {
			continue
		}
		if flags&syscall.FD_CLOEXEC == 0 {
			if _, err := syscall.Fcntl(fd, syscall.F_SETFD, syscall.FD_CLOEXEC); err == nil {
				sealed++
			}
		}
	}
	if os.Getenv("CONMON_HURD_DEBUG_FDS") != "" {
		fmt.Fprintf(os.Stderr, "conmon-hurd: sealed %d inherited fds\n", sealed)
	}
}

// relocateInheritedFD dups an inherited pipe fd to a high number
// (>=100) with CLOEXEC set and closes the original low slot. Libpod
// passes sync/start/attach as ExtraFiles (fds 3..N, CLOEXEC cleared);
// left in place they leak into the runtime CLI and sentry spawns
// and shift gVisor's donation fd numbering (ExtraFiles are assumed
// to start at fd 3 in the child), corrupting guest stdio (writes
// fail EBADF). Verified experimentally via a Python driver
// reproducing the failure without podman.
func relocateInheritedFD(f *os.File) *os.File {
	nfd, err := syscall.Fcntl(int(f.Fd()), syscall.F_DUPFD_CLOEXEC, 100)
	if err != nil || nfd < 100 {
		sealInheritedFD(f)
		return f
	}
	old := int(f.Fd())
	nf := os.NewFile(uintptr(nfd), f.Name())
	_ = f.Close()
	_ = old
	return nf
}

func readNonce(f *os.File) ([]byte, error) {
	buf := make([]byte, 1)
	_, err := f.Read(buf)
	return buf, err
}

func writeSync(f *os.File, si syncInfo) {
	b, _ := json.Marshal(si)
	_, _ = f.Write(append(b, '\n'))
}

func k8sLogPath(logDriver string) string {
	const prefix = "k8s-file:"
	if strings.HasPrefix(logDriver, prefix) {
		return strings.TrimPrefix(logDriver, prefix)
	}
	return ""
}

// k8s log writer: libpod/logs parses
// "<RFC3339Nano> <stream> <F|P> <msg>\n"; stream is stdout|stderr,
// F = full line. Partial lines (no trailing newline yet) are
// buffered across writes and emitted with P on overflow flush.
// conmonAttachBufferSize (8193 incl. type byte) caps a single
// framed message; log writer mirrors that chunking.
type k8sLogWriter struct {
	mu     sync.Mutex
	f      *os.File
	stream string // "stdout" | "stderr"
	pending []byte
}

func newK8sLogWriter(path, stream string) *k8sLogWriter {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil
	}
	return &k8sLogWriter{f: f, stream: stream}
}

func (w *k8sLogWriter) Close() {
	if w != nil && w.f != nil {
		w.flushPending()
		_ = w.f.Close()
	}
}

func (w *k8sLogWriter) Write(p []byte) (int, error) {
	if w == nil {
		return len(p), nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = append(w.pending, p...)
	for {
		i := indexByte(w.pending, '\n')
		if i < 0 {
			break
		}
		line := w.pending[:i]
		w.pending = append([]byte(nil), w.pending[i+1:]...)
		w.writeLine(line, "F")
	}
	return len(p), nil
}

func (w *k8sLogWriter) flushPending() {
	if len(w.pending) > 0 {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.writeLine(w.pending, "P")
		w.pending = nil
	}
}

func (w *k8sLogWriter) writeLine(line []byte, typ string) {
	ts := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
	fmt.Fprintf(w.f, "%s %s %s %s\n", ts, w.stream, typ, line)
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

// stdoutTee/stderrTee are package-level so doCreate's parent can
// register attach broadcast before spawning the watcher child; the
// child re-registers after re-exec via runWatcher. Both point into
// the same attachConnSet instance in each process.
var (
	stdoutTee io.Writer
	stderrTee io.Writer
)

// shuttleDebug, when set (watcher only), receives per-read shuttle
// diagnostics. The watcher's stderr has no reader after podman
// start returns, so diagnostics go to the bundle watcher.log.
var shuttleDebug func(format string, args ...any)

func shuttle(r io.Reader, dst io.Writer, logW io.Writer, tee io.Writer, teeType byte) {
	if r == nil {
		return
	}
	if shuttleDebug != nil {
		shuttleDebug("shuttle start type=%d", teeType)
	}
	buf := make([]byte, 8192)
	for {
		n, err := r.Read(buf)
		if shuttleDebug != nil {
			shuttleDebug("shuttle type=%d read n=%d err=%v", teeType, n, err)
		}
		if n > 0 {
			chunk := buf[:n]
			_, _ = dst.Write(chunk)
			if logW != nil {
				_, _ = logW.Write(chunk)
			}
			if tee != nil {
				// Framed attach protocol: 1 type byte + payload,
				// datagram-sized; cap at the attach buffer libpod
				// reads with (8193 incl. type byte).
				chunk = chunk[:min(len(chunk), attachChunkSize)]
				msg := make([]byte, 0, len(chunk)+1)
				msg = append(msg, teeType)
				msg = append(msg, chunk...)
				_, _ = tee.Write(msg)
			}
		}
		if err != nil {
			return
		}
	}
}

func writeExitFiles(a *createArgs, code int, watchErr error) {
	if a.exitDir != "" {
		p := filepath.Join(a.exitDir, a.containerID)
		_ = os.MkdirAll(filepath.Dir(p), 0o750)
		_ = os.WriteFile(p, []byte(strconv.Itoa(code)), 0o644)
	}
	if a.persistDir != "" {
		_ = os.MkdirAll(a.persistDir, 0o750)
		_ = os.WriteFile(filepath.Join(a.persistDir, "exit"), []byte(strconv.Itoa(code)), 0o644)
	}
	if watchErr != nil {
		_ = watchErr
	}
	if a.exitCommand != "" {
		parts := append([]string{a.exitCommand}, a.exitCommandArgs...)
		if len(parts) > 0 {
			// Run detached, mirroring the C conmon: the cleanup
			// command (`podman cleanup --rm`) takes the libpod
			// DB lock, which the still-running `podman run`
			// process holds while it waits for the exit file.
			// Running it synchronously here deadlocks: cleanup
			// waits for the DB, podman waits for cleanup's
			// effects (verified: "beginning transaction:
			// locking protocol" hang after every attached run).
			// Detached, cleanup proceeds once podman releases
			// the lock on exit. The child inherits stdio so
			// its diagnostics still land in conmon's log.
			cmd := exec.Command(parts[0], parts[1:]...)
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			_ = cmd.Start()
		}
	}
}

// spawnWatcher re-execs this binary as the daemon watcher child.
// The child inherits no sync/start pipes: the parent closes its
// copies before spawning. Stdio is inherited so sandboxed app output
// the runtime emits on its own stdio (runsc create does not emit app
// output; only the watcher-run `wait` JSON goes to a pipe) still
// lands in conmon's log. Sandbox stdio FIFO read ends are passed as
// ExtraFiles (fds 3/4 in the child): reopening them by path in the
// watcher hangs on Hurd — after the parent's read ends close, a
// fresh blocking O_RDONLY open never completes even with a writer
// present (fifo translator quirk, verified in isolation), leaving
// zero registered readers and guest writes failing EPIPE/EBADF.
// Inheritance keeps reader registration continuous across the
// handoff. Setsid detaches the child from the parent's session so
// libpod's process-group cleanup cannot kill it.
func spawnWatcher(argv []string, stdioReadEnds ...*os.File) (int, error) {
	exe := os.Args[0]
	if !strings.Contains(exe, "/") {
		p, err := exec.LookPath(exe)
		if err != nil {
			return 0, fmt.Errorf("locating conmon-hurd binary: %w", err)
		}
		exe = p
	}
	cmd := exec.Command(exe, argv...)
	env := os.Environ()
	// watcherEnv is checked in main before flag parsing.
	found := false
	for i, e := range env {
		if strings.HasPrefix(e, watcherEnv+"=") {
			env[i] = watcherEnv + "=1"
			found = true
		}
	}
	if !found {
		env = append(env, watcherEnv+"=1")
	}
	cmd.Env = env
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = stdioReadEnds
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	return cmd.Process.Pid, nil
}

// runscWaitResult mirrors `runsc wait` stdout JSON:
//
//	{"id":"<cid>","exitStatus":<int>}
//
// runsc's waitResult.exitStatus is 128+signal when the guest was
// signaled, else the guest exit code (runsc/cmd/wait.go).
type runscWaitResult struct {
	ID         string `json:"id"`
	ExitStatus int    `json:"exitStatus"`
}

// waitForContainerExit returns the container's exit status by
// running `<runtime> wait <cid>`. The runtime is invoked with the
// same forwarded runtime args as create so both commands agree on
// the sandbox store (--root) and log destination.
//
// `runsc wait` issued before start fails its Wait RPC ("not
// started"), after which the CLI falls back to waiting for the
// sandbox *process* to stop and then errors (the recorded-status
// fallback only works for the spawning parent, s.child). That
// fallback consumes the whole lifecycle in one call, so the watcher
// must not call wait before the container is running: it polls
// `<runtime> state` until running, then calls wait, whose RPC
// blocks in the kernel wait and returns the true status at exit.
// If the running window is missed entirely, wait is retried while
// the sandbox pid (from the pidfile runsc create wrote) is alive;
// if the sandbox dies first, the status is unavailable and 1 is
// reported.
func waitForContainerExit(a *createArgs) (int, error) {
	// Forward libpod's runtime args verbatim: they are global flags
	// (--log/--log-format/--root/--cgroup-manager...) and must precede
	// the verb, exactly as in doCreate, so wait agrees with create on
	// the sandbox store and log destination. Filtering by prefix
	// would break value pairs split across tokens (e.g. "--log" and
	// its path are separate --runtime-arg values).
	run := func(verb string) ([]byte, error) {
		args := append([]string{}, a.runtimeArgs...)
		args = append(args, verb, a.containerID)
		cmd := exec.Command(a.runtime, args...)
		cmd.Env = os.Environ()
		return cmd.Output()
	}

	// Sandbox pid for liveness gating. The pidfile holds the sandbox
	// (sentry) pid. If it cannot be read, fall back to a single wait
	// attempt sequence gated only by the deadline.
	sandboxPid := 0
	if a.pidFile != "" {
		if b, err := os.ReadFile(a.pidFile); err == nil {
			sandboxPid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
	}
	alive := func() bool {
		if sandboxPid <= 0 {
			return true // unknown: keep retrying until deadline
		}
		return syscall.Kill(sandboxPid, 0) == nil
	}

	// Diagnostics: the watcher's stderr goes to conmon's inherited
	// stderr pipe, which has no reader after podman start returns.
	// Mirror key events to <bundle>/watcher.log for forensics (the
	// bundle userdata dir outlives the persist dir, which libpod
	// cleans up after consuming the exit file).
	watcherLogInit(a.bundle)
	wlog := watcherLogf
	wlog("watcher start pid=%d pidFile=%s container=%s", sandboxPid, a.pidFile, a.containerID)

	tryWait := func() (int, bool, error) {
		out, err := run("wait")
		if err != nil {
			return 0, false, err
		}
		var res runscWaitResult
		if jerr := json.Unmarshal(out, &res); jerr != nil {
			return 0, false, fmt.Errorf("decoding runsc wait output %q: %w", string(out), jerr)
		}
		if res.ExitStatus < 0 {
			return 1, true, nil
		}
		return res.ExitStatus, true, nil
	}

	deadline := time.Now().Add(30 * time.Minute)
	// Phase 1: poll state until running (or stopped, meaning the
	// running window was missed). Calling wait before running would
	// burn the lifecycle in the CLI fallback (see doc comment).
	//
	// Delay the first poll briefly: in attached mode libpod issues
	// `runsc start` ~1s after create, and state RPCs landing
	// exactly during the start transition intermittently wedge
	// the sandbox in `created` (guest never runs; verified
	// repeatedly on Hurd while detached starts seconds later are
	// reliable). Sandbox boot to running takes tens of seconds
	// here, so a 3s delay costs nothing; fast guests that exit
	// inside the window are still caught (stopped observation +
	// phase-2 exitstatus fallback).
	time.Sleep(3 * time.Second)
	for time.Now().Before(deadline) {
		out, err := run("state")
		if err == nil {
			var st struct {
				Status string `json:"status"`
			}
			if jerr := json.Unmarshal(out, &st); jerr == nil {
				switch st.Status {
				case "running", "stopped":
					wlog("state=%s observed, calling wait", st.Status)
					goto waitNow
				}
			}
		} else if !alive() {
			wlog("state poll failed and sandbox dead: %v", err)
			return 1, fmt.Errorf("sandbox died before running was observed: %v", err)
		}
		time.Sleep(250 * time.Millisecond)
	}
	return 1, fmt.Errorf("timed out waiting for container to run")

waitNow:
	// Phase 2: wait for the true status. Normally the first call
	// blocks in the kernel wait and returns at exit. Retry while
	// the sandbox lives (transient RPC failures around teardown).
	for time.Now().Before(deadline) {
		code, ok, err := tryWait()
		if ok {
			wlog("wait ok status=%d", code)
			return code, nil
		}
		if !alive() {
			detail := err.Error()
			if ee, ok := err.(*exec.ExitError); ok {
				detail = fmt.Sprintf("%v (stderr: %s)", err, strings.TrimSpace(string(ee.Stderr)))
			}
			wlog("wait failed, sandbox dead: %s", detail)
			return 1, fmt.Errorf("runsc wait failed after sandbox exit: %s", detail)
		}
		wlog("wait retry (sandbox alive): %v", err)
		time.Sleep(100 * time.Millisecond)
	}
	return 1, fmt.Errorf("timed out waiting for container exit")
}

// --- create mode ---

// collectFIFO waits (bounded) for a blocking FIFO open goroutine
// to deliver its result. Without a bound, a shell that dies
// before opening its redirection write ends leaves the parent
// blocked forever in the channel receive (goroutines leak,
// libpod create hangs with no error). On timeout the caller
// kills the spawn and reports failure; the blocked opener
// goroutine exits with the process.
func collectFIFO(ch <-chan *os.File, timeout time.Duration) (*os.File, error) {
	select {
	case f := <-ch:
		if f == nil {
			return nil, fmt.Errorf("fifo open failed")
		}
		return f, nil
	case <-time.After(timeout):
		return nil, fmt.Errorf("timed out opening fifo read end")
	}
}

func doCreate(a *createArgs) error {
	syncFD := envFD("_OCI_SYNCPIPE")
	startFD := envFD("_OCI_STARTPIPE")
	if syncFD < 0 || startFD < 0 {
		return fmt.Errorf("missing _OCI_SYNCPIPE/_OCI_STARTPIPE (fd %d/%d)", syncFD, startFD)
	}
	syncPipe := relocateInheritedFD(os.NewFile(uintptr(syncFD), "syncpipe"))
	startPipe := relocateInheritedFD(os.NewFile(uintptr(startFD), "startpipe"))

	if a.conmonPidFile != "" {
		if err := os.WriteFile(a.conmonPidFile, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			return fmt.Errorf("writing conmon pidfile: %w", err)
		}
	}

	// Main-container attach socket: libpod's Attach() connects to
	// AttachSocketPath (see libpod/oci_conmon_attach_hurd.go). Hurd
	// sun_path is 108 bytes and bundle paths exceed it, so the
	// socket lives in /run/libpod/attach/<short-id>; libpod and this
	// shim must agree on that path (keep in sync).
	attachSockPath := attachSocketPathFor(a.containerID, false)
	if err := os.Remove(attachSockPath); err != nil && !os.IsNotExist(err) {
		writeSync(syncPipe, syncInfo{Data: -1, Message: err.Error()})
		return err
	}
	// libpod dials the attach socket as unixpacket (SOCK_SEQPACKET,
	// matching the C conmon); Hurd pflocal rejects stream<->packet
	// connects with ENOTSUP (verified by probe), so a stream
	// listener here silently breaks every attach.
	attachLn, err := net.Listen("unixpacket", attachSockPath)
	if err != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("listen attach: %v", err)})
		return err
	}
	defer attachLn.Close()
	// Go's UnixListener.Close unlinks the socket path by default
	// for Listen-created listeners (unlink:true), which would
	// delete the path the watcher still serves via the inherited
	// fd. Disable it; the watcher's deferred Remove owns cleanup.
	if ul, ok := attachLn.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	// Deliberately NO os.Remove(attachSockPath) here: the parent
	// exits milliseconds after spawning the watcher, which
	// inherits this listener (ExtraFiles fd 5) and owns the
	// socket path for the container's lifetime. Removing here
	// unlinks the path while the watcher still listens, so
	// libpod's dial fails ENOENT for the container's whole life
	// (verified: /run/libpod/attach empty while running). The
	// watcher removes the path at exit. On create-failure paths
	// the stale socket file is harmless: the next create for
	// the same ID removes it before Listen (above), and a
	// failed Listen here still binds a fresh socket.
	// Deliberately no accept loop in the parent: its lifetime is
	// milliseconds (sync, spawn runtime, spawn watcher, exit), and
	// an accept here races the watcher's accept on the inherited
	// listener. A client that connects in that window sits in the
	// kernel backlog until the watcher accepts it; kernel backlog
	// holds the connection but carries no data, which is fine
	// because the container has not started yet (libpod's start
	// nonce gates it) and nothing is written before start.
	_ = attachLn

	if _, err := readNonce(startPipe); err != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("reading start pipe: %v", err)})
		return err
	}

	// Runtime args (e.g. --log, --log-format, --cgroup-manager from
	// libpod) are global runsc flags and must precede the verb; the
	// C conmon places them there. Verb flags (--bundle/--pid-file)
	// follow the verb. Appending runtime args after the container
	// ID made runsc reject them as unknown create flags.
	runtimeArgs := append([]string{}, a.runtimeArgs...)
	runtimeArgs = append(runtimeArgs, "create", "--bundle", a.bundle)
	if a.pidFile != "" {
		runtimeArgs = append(runtimeArgs, "--pid-file", a.pidFile)
	}
	runtimeArgs = append(runtimeArgs, a.containerID)

	// Sandbox stdio: named FIFOs in the bundle, mirroring a shell
	// redirection (the configuration proven to work with the sentry
	// on Hurd). Anonymous pipe fds from os.Pipe lose write
	// capability somewhere in the conmon→create→prewarmer→sentry
	// donation chain (guest writes fail EBADF while the same fds
	// opened by path work). Reader registration continuity across
	// the parent->watcher handoff is by FD inheritance (ExtraFiles),
	// not reopen-by-path: reopening after the parent's read ends
	// close hangs forever on Hurd's fifo translator (verified).
	stdoutFIFO := filepath.Join(a.bundle, "stdio.stdout.fifo")
	stderrFIFO := filepath.Join(a.bundle, "stdio.stderr.fifo")
	// NB: do not remove the FIFOs here: the parent exits right after
	// spawning the watcher, which owns them from inherited read
	// ends; the watcher removes the paths when the container exits.
	for _, fifo := range []string{stdoutFIFO, stderrFIFO} {
		_ = os.Remove(fifo)
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("mkfifo %s: %v", fifo, err)})
			return err
		}
	}
	// Open read ends with blocking O_RDONLY in goroutines (they
	// rendezvous with the shell's write-end opens below). A
	// nonblocking O_RDONLY open does NOT register a reader with
	// Hurd's fifo translator (verified with a fake sentry: guest
	// FIFO writes fail EPIPE despite the open succeeding), while a
	// blocking open — the `cat fifo &` manual pattern — does.
	// The parent only holds the read ends (no reading; see below);
	// the watcher is the sole reader.
	openReadEnd := func(path string) <-chan *os.File {
		ch := make(chan *os.File, 1)
		go func() {
			f, err := os.OpenFile(path, os.O_RDONLY, 0)
			if err != nil {
				ch <- nil
				return
			}
			ch <- f
		}()
		return ch
	}
	stdoutRChan := openReadEnd(stdoutFIFO)
	stderrRChan := openReadEnd(stderrFIFO)
	var stdoutR, stderrR *os.File
	defer func() {
		if stdoutR != nil {
			stdoutR.Close()
		}
		if stderrR != nil {
			stderrR.Close()
		}
	}()

	// Spawn the create CLI through /bin/sh with redirections to the
	// FIFOs, rather than Go exec with Stdout=*os.File: on Hurd the
	// Go-exec→runsc→prewarmer→sentry donation chain corrupts stdio
	// port rights (guest writes fail EBADF, verified experimentally)
	// while a glibc shell performing the same redirection works.
	// The full command is inlined (mirroring the verified manual
	// configuration); paths are %q-quoted for the shell.
	quotedArgs := make([]string, 0, len(runtimeArgs)+1)
	quotedArgs = append(quotedArgs, fmt.Sprintf("%q", a.runtime))
	for _, arg := range runtimeArgs {
		quotedArgs = append(quotedArgs, fmt.Sprintf("%q", arg))
	}
	script := fmt.Sprintf("exec %s > %q 2> %q", strings.Join(quotedArgs, " "), stdoutFIFO, stderrFIFO)
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = os.Environ()
	cmd.Stdin = nil // create consumes no stdin; stdio is the sandbox's, via runsc

	sealAllFDs()

	runErr := cmd.Start()
	if runErr != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: runErr.Error()})
		return runErr
	}
	// Collect the FIFO read ends (rendezvous with the shell's
	// write-end opens completes the blocking opens). Held open
	// but never read by the parent (see below).
	stdoutR, err = collectFIFO(stdoutRChan, 30*time.Second)
	if err == nil {
		stderrR, err = collectFIFO(stderrRChan, 30*time.Second)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("opening stdio FIFO read ends failed: %v", err)})
		return fmt.Errorf("opening stdio FIFO read ends failed: %w", err)
	}

	// The parent deliberately does NOT read the FIFOs: competing
	// readers in the parent destabilize sandbox stdio donation on
	// Hurd (guest writes fail EBADF when the parent shuttles, work
	// when a single detached reader holds the read ends — verified
	// experimentally). The parent only holds the read ends open
	// (preventing writer block/EPIPE during create); the watcher
	// is the sole reader from spawn onward, shuttling to the k8s
	// log and attach broadcast. Data written during the create
	// window buffers in the FIFOs (64KiB) until the watcher reads.
	// stdoutTee/stderrTee are package-level and only set by the
	// watcher; the parent never shuttles, so leave them nil here.

	// The sync data must be the sandbox pid (which libpod stores as
	// the container pid and later kills/signals directly), not the
	// transient `runsc create` CLI pid. runsc writes the sandbox
	// pid to --pid-file before returning; wait for it briefly
	// rather than racing the CLI exit.
	pid, err := readSandboxPid(a.pidFile, cmd)
	if err != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: err.Error()})
		return err
	}
	// cmd.Wait reaps the create CLI; its exit code means "sandbox
	// created", not "container exited" — never write exit files
	// from it (that was the premature-exit bug).
	waitErr := cmd.Wait()
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok && ee.ExitCode() != 0 {
			msg := fmt.Sprintf("runsc create failed: %v", waitErr)
			writeSync(syncPipe, syncInfo{Data: -1, Message: msg})
			return waitErr
		}
		if _, ok := waitErr.(*exec.ExitError); !ok {
			writeSync(syncPipe, syncInfo{Data: -1, Message: waitErr.Error()})
			return waitErr
		}
	}
	writeSync(syncPipe, syncInfo{Data: pid})

	// Spawn the daemon watcher and exit. libpod's createOCIContainer
	// does cmd.Wait() on conmon then reads the sync pipe (see
	// libpod/oci_conmon_common.go); the parent must exit promptly
	// after the sync write, exactly like real conmon's fork. The
	// watcher re-execs into runWatcher, which runs `runsc wait`,
	// writes exit files on container exit, and keeps serving the
	// attach socket for the container's life.
	syncPipe.Close()
	startPipe.Close()
	// Pass the attach listener to the watcher via ExtraFiles (fd 5
	// there): rebinding the socket path in the watcher leaves a
	// connect gap that kills attached `podman run` (libpod attaches
	// before start and tears down on connect failure).
	var attachLnFile *os.File
	if ul, ok := attachLn.(*net.UnixListener); ok {
		if f, ferr := ul.File(); ferr == nil {
			attachLnFile = f
			defer attachLnFile.Close()
		}
	}
	watcherPID, err := spawnWatcher(os.Args[1:], stdoutR, stderrR, attachLnFile)
	if err != nil {
		// No watcher means no exit files and a deaf attach socket;
		// libpod has already consumed the sync success, so the
		// failure surfaces in logs rather than as a create error.
		fmt.Fprintf(os.Stderr, "conmon-hurd: spawning watcher: %v\n", err)
	} else if a.conmonPidFile != "" && watcherPID > 0 {
		// Libpod polls ConmonPID (from this pidfile) to detect
		// container exit in WaitForExit. It must name the watcher
		// daemon -- this parent exits immediately, and a dead-pid
		// there makes `podman wait` return before the exit file
		// exists ("no such exit code"). The C conmon's fork model
		// records the daemon child's pid the same way. Overwrite
		// the early self-write with the watcher's pid.
		_ = os.WriteFile(a.conmonPidFile, []byte(strconv.Itoa(watcherPID)), 0o644)
	}
	return nil
}

// readSandboxPid polls a.pidFile for the sandbox pid runsc writes,
// bounded by the create CLI's lifetime: if the CLI exits first the
// pidfile read is attempted one final time before failing.
func readSandboxPid(pidFile string, cmd *exec.Cmd) (int, error) {
	if pidFile == "" {
		return cmd.Process.Pid, nil
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		b, err := os.ReadFile(pidFile)
		if err == nil {
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && pid > 0 {
				return pid, nil
			}
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("runsc create did not write pid file %s", pidFile)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// runWatcher is the daemonized child of doCreate. It re-creates the
// attach socket listener (the parent's listener fd was not inherited
// across the close, and recreating is safe because the socket path
// still exists from the parent's Listen), forwards attach stdin to
// the sandbox, runs `runsc wait`, and writes exit files.
// Shared watcher.log handle. Opened once by runWatcher (and
// lazily by waitForContainerExit's wlog via watcherLogf), written
// under a mutex so shuttle and wait goroutines cannot interleave
// partial lines. The fd leaks for the watcher's lifetime by
// design (process exit closes it).
var (
	watcherLogMu   sync.Mutex
	watcherLogFile *os.File
	watcherLogPath string
)

func watcherLogInit(bundle string) {
	watcherLogPath = filepath.Join(bundle, "watcher.log")
}

func watcherLogf(format string, args ...any) {
	if watcherLogPath == "" {
		return
	}
	watcherLogMu.Lock()
	defer watcherLogMu.Unlock()
	if watcherLogFile == nil {
		f, err := os.OpenFile(watcherLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		watcherLogFile = f
	}
	fmt.Fprintf(watcherLogFile, "%s "+format+"\n", append([]any{time.Now().Format(time.RFC3339)}, args...)...)
}

func watcherLog(format string, args ...any) { watcherLogf(format, args...) }

func runWatcher(argv []string) error {
	a, err := parseCreateArgs(argv)
	if err != nil {
		return err
	}
	if a.restore != "" {
		return fmt.Errorf("--restore is not supported by conmon-hurd yet")
	}

	attachSockPath := attachSocketPathFor(a.containerID, false)
	if err := os.MkdirAll(filepath.Dir(attachSockPath), 0o750); err != nil {
		return fmt.Errorf("watcher attach dir: %w", err)
	}
	// Inherit the parent's attach listener (ExtraFiles fd 5, see
	// spawnWatcher) so the socket path never gaps. Fall back to
	// rebinding if inheritance fails (manual watcher invocation).
	var ln net.Listener
	inherited := false
	if lf := os.NewFile(5, "watcher-attach-listener"); lf != nil {
		if ul, uerr := net.FileListener(lf); uerr == nil {
			ln = ul
			inherited = true
			// FileListener takes ownership of lf; clear its
			// finalizer so GC cannot double-close the fd from
			// under the listener.
			runtime.SetFinalizer(lf, nil)
		} else {
			lf.Close()
		}
	}
	if ln == nil {
		_ = os.Remove(attachSockPath)
		var err error
		ln, err = net.Listen("unixpacket", attachSockPath)
		if err != nil {
			return fmt.Errorf("watcher listen attach: %w", err)
		}
	}
	// Closing a FileListener-derived UnixListener panics in Go's
	// Hurd net code (observed); the watcher exits immediately after
	// anyhow, so skip the close (and its deferred socket remove is
	// still needed) for the inherited listener.
	if !inherited {
		defer ln.Close()
	}
	defer os.Remove(attachSockPath)
	attachConns := &attachConnSet{}
	stdoutTee = attachConns
	stderrTee = attachConns

	// Sandbox stdio stdin: attach clients' input must reach the
	// guest process. runsc holds the sandbox stdio in the sentry;
	// conmon's stdin forwarding in the C implementation writes to
	// the runtime's stdin pipe, which for runsc is the pipe the
	// sentry inherits. This shim's create CLI stdin is nil (see
	// doCreate), so client stdin is drained at accept time; guest
	// stdin arrives with sandbox stdio plumbing (gVisor Phase C
	// stdio work). Draining prevents client hangs (podman attach
	// with stdin attached blocks otherwise).
	go acceptAttachLoop(ln, attachConns)

	logPath := k8sLogPath(a.logDriver)
	stdoutLog := newK8sLogWriter(logPath, "stdout")
	stderrLog := newK8sLogWriter(logPath, "stderr")
	defer stdoutLog.Close()
	defer stderrLog.Close()

	// Continue shuttling sandbox stdio from the FIFO read ends
	// inherited via ExtraFiles (fds 3/4, see spawnWatcher) for the
	// container's life. Diagnostics go to <bundle>/watcher.log
	// (same convention as waitForContainerExit's wlog).
	// Open watcher.log once (the per-call open/close made every
	// shuttle read event two syscalls and interleaved appends
	// from the two shuttle goroutines). Package-level helpers
	// below share this handle under a mutex.
	watcherLogInit(a.bundle)
	shuttleDebug = watcherLog
	if os.Getenv("CONMON_HURD_SHUTTLE_DEBUG") == "" {
		// Per-read shuttle diagnostics are extremely noisy (one
		// line per 8KiB read); keep only start/EOF lines unless
		// explicitly requested.
		shuttleDebug = func(format string, args ...any) {
			if strings.Contains(format, "read n=") && !strings.Contains(format, "err=EOF") {
				return
			}
			watcherLog(format, args...)
		}
	}
	var shuttleWG sync.WaitGroup
	for _, spec := range []struct {
		fd   uintptr
		name string
		typ  byte
		tee  io.Writer
		logW io.Writer
		dst  io.Writer
	}{
		{3, "stdio.stdout.fifo", attachPipeStdout, stdoutTee, stdoutLog, os.Stdout},
		{4, "stdio.stderr.fifo", attachPipeStderr, stderrTee, stderrLog, os.Stderr},
	} {
		f := os.NewFile(spec.fd, "watcher-"+spec.name)
		shuttleWG.Add(1)
		go func(f *os.File, typ byte, tee, logW, dst io.Writer) {
			defer shuttleWG.Done()
			defer f.Close()
			shuttle(f, dst, logW, tee, typ)
		}(f, spec.typ, spec.tee, spec.logW, spec.dst)
	}

	code, werr := waitForContainerExit(a)
	if werr != nil {
		fmt.Fprintf(os.Stderr, "conmon-hurd watcher: %v\n", werr)
	}
	// Exit sequencing (all three steps, in order):
	//  1. drain shuttles (below),
	//  2. write exit files,
	//  3. signal attach EOF (closeAll).
	// Libpod's attached-run path treats attach EOF as "container
	// done": it reads the exit code (exit file) and, for --rm,
	// deletes the sandbox. EOF-before-exit-file races both (no
	// file -> spurious RC=1; delete landing mid-wait -> FetchSpec
	// failure). Exit-file-first makes EOF imply the code is
	// recorded. Draining first (bounded) ensures buffered FIFO
	// output reaches attach clients and the k8s log before EOF;
	// clients that already left the set (stdin half-close) may
	// still miss a tail that arrives after their half-close,
	// matching the C conmon's close-on-exit behaviour closely
	// enough for exit-code-driven clients.
	// Drain buffered FIFO output BEFORE writing exit files and
	// signalling attach EOF. Shuttle goroutines exit on FIFO
	// EOF (writers gone at sandbox exit); skipping the join
	// discards whatever tail they have not yet read (up to
	// 64KiB per FIFO -- exactly the fast-container output most
	// likely to still be buffered), and writeExitFiles-first
	// lets libpod exit (closing the attach client's stdout)
	// while the watcher is still trying to deliver it. Bounded
	// join: a leaked write end (guest grandchild) must not
	// hang watcher exit forever. Exit files still precede EOF
	// and watcher death, so libpod's wait-for-exit-code sees a
	// recorded code.
	shuttleDone := make(chan struct{})
	go func() {
		shuttleWG.Wait()
		close(shuttleDone)
	}()
	select {
	case <-shuttleDone:
	case <-time.After(10 * time.Second):
	}
	writeExitFiles(a, code, werr)
	attachConns.closeAll()
	// Clean up stdio FIFOs now that the container has exited (see
	// doCreate for why the parent must not remove them).
	_ = os.Remove(filepath.Join(a.bundle, "stdio.stdout.fifo"))
	_ = os.Remove(filepath.Join(a.bundle, "stdio.stderr.fifo"))
	return nil
}

// --- exec mode ---

// doExec is the short-lived parent libpod waits on. It listens on
// the exec attach socket, signals attach-ready, spawns the daemon
// exec child (inheriting the listener and sync pipe), consumes the
// start nonce, accepts libpod's attach connection, spawns
// `runsc exec` through sh+FIFOs, reports the exec pid on the sync
// pipe, then exits. Libpod's ExecContainer does execCmd.Wait()
// before reading the sync pid, so the parent must not linger for
// the session (the C conmon forks the same way); the child owns
// stdio forwarding and exit files.
func doExec(a *createArgs) error {
	syncFD := envFD("_OCI_SYNCPIPE")
	startFD := envFD("_OCI_STARTPIPE")
	attachFD := envFD("_OCI_ATTACHPIPE")
	if syncFD < 0 || startFD < 0 || attachFD < 0 {
		return fmt.Errorf("missing _OCI_SYNCPIPE/_OCI_STARTPIPE/_OCI_ATTACHPIPE (fd %d/%d/%d)", syncFD, startFD, attachFD)
	}
	syncPipe := relocateInheritedFD(os.NewFile(uintptr(syncFD), "syncpipe"))
	startPipe := relocateInheritedFD(os.NewFile(uintptr(startFD), "startpipe"))
	attachPipe := relocateInheritedFD(os.NewFile(uintptr(attachFD), "attachpipe"))

	if a.conmonPidFile != "" {
		_ = os.WriteFile(a.conmonPidFile, []byte(strconv.Itoa(os.Getpid())), 0o644)
	}

	// Exec attach socket: libpod connects via ExecAttachSocketPath
	// (short Hurd path, see attachSocketPathFor). The session UUID
	// arrives as -u; the container ID is -c.
	attachSockPath := attachSocketPathFor(a.containerUUID, true)
	if err := os.MkdirAll(filepath.Dir(attachSockPath), 0o750); err != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: err.Error()})
		return err
	}
	if err := os.Remove(attachSockPath); err != nil && !os.IsNotExist(err) {
		writeSync(syncPipe, syncInfo{Data: -1, Message: err.Error()})
		return err
	}
	ln, err := net.Listen("unixpacket", attachSockPath)
	if err != nil {
		writeSync(attachPipe, syncInfo{Data: -1, Message: fmt.Sprintf("listen attach: %v", err)})
		writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("listen attach: %v", err)})
		return err
	}
	// The daemon child inherits this listener (ExtraFiles) and owns
	// the socket path; the parent's Close must not unlink it
	// (Go unlinks Listen-created listeners on Close by default).
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	lnFile, ferr := ln.(*net.UnixListener).File()
	if ferr != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("listener file: %v", ferr)})
		return ferr
	}
	defer lnFile.Close()
	defer ln.Close()

	// Signal libpod (attachToExec step 2) that the socket is ready.
	// Libpod then connects and writes the start nonce.
	writeSync(attachPipe, syncInfo{Data: 0})

	// Spawn the daemon child before blocking on the start nonce:
	// it inherits the listener and the (relocated) sync pipe so it
	// can report the exec pid after this parent exits. The child
	// blocks on Accept until libpod connects.
	if err := spawnExecChild(lnFile, syncPipe); err != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("spawn exec child: %v", err)})
		return err
	}
	// Parent no longer needs its pipe copies; closing them leaves
	// the child's inherited dups as the sole writers/readers.
	syncPipe.Close()
	attachPipe.Close()

	if _, err := readNonce(startPipe); err != nil {
		// The child also fails (its start pipe copy sees EOF when
		// this process exits); nothing else to report here.
		return fmt.Errorf("reading start pipe: %w", err)
	}
	// Accept libpod's attach connection so spawn ordering matches
	// the C conmon (child re-accepts? No: the child owns the
	// listener and accepts; the parent only consumes the start
	// nonce. The connection sits in the kernel backlog until the
	// child accepts it.)
	_ = ln

	// The child writes the sync pid once `runsc exec` is spawned.
	// Relay it through this parent? No: libpod reads the sync pipe
	// after execCmd.Wait(), and this parent exits below, which is
	// what unblocks that Wait. The child's write lands in the
	// pipe buffer for libpod to read. Wait briefly for the child
	// to spawn (bounded): poll the exec pidfile the child writes.
	if a.pidFile != "" {
		deadline := time.Now().Add(30 * time.Second)
		for {
			if b, rerr := os.ReadFile(a.pidFile); rerr == nil && len(b) > 0 {
				break
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	return nil
}

// spawnExecChild re-execs this binary as the daemon exec child.
// ExtraFiles order: fd 3 = attach listener, fd 4 = sync pipe.
// Setsid detaches from libpod's process-group cleanup.
func spawnExecChild(lnFile *os.File, syncPipe *os.File) error {
	exe := os.Args[0]
	if !strings.Contains(exe, "/") {
		p, err := exec.LookPath(exe)
		if err != nil {
			return fmt.Errorf("locating conmon-hurd binary: %w", err)
		}
		exe = p
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	env := os.Environ()
	found := false
	for i, e := range env {
		if strings.HasPrefix(e, execEnv+"=") {
			env[i] = execEnv + "=1"
			found = true
		}
	}
	if !found {
		env = append(env, execEnv+"=1")
	}
	cmd.Env = env
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{lnFile, syncPipe}
	return cmd.Start()
}

// runExecChild is the daemonized exec session owner. It inherits
// the parent's attach listener (fd 3) and sync pipe (fd 4) via
// ExtraFiles, accepts libpod's attach connection, spawns
// `runsc exec` through /bin/sh with FIFO stdio (see doCreate for
// why Go-exec stdio corrupts donation on Hurd), forwards framed
// stdio both ways, and writes the exec pid to the sync pipe plus
// exit files at completion.
func runExecChild(argv []string) error {
	a, err := parseCreateArgs(argv)
	if err != nil {
		return err
	}
	lf := os.NewFile(3, "exec-attach-listener")
	ln, err := net.FileListener(lf)
	if err != nil {
		return fmt.Errorf("exec child listener: %w", err)
	}
	runtime.SetFinalizer(lf, nil)
	// FileListener-derived listeners default to no unlink on
	// Close; the deferred Remove below owns path cleanup.
	attachSockPath := attachSocketPathFor(a.containerUUID, true)
	defer os.Remove(attachSockPath)
	syncPipe := os.NewFile(4, "exec-syncpipe")

	// runsc exec --process <spec> <container-id>
	// Libpod passes -c = real container ID, -u = session UUID,
	// -b = exec bundle path; --exec-process-spec is the absolute
	// process.json path runsc --process expects. Runtime args are
	// global flags and precede the verb (see doCreate).
	if a.execProcessSpec == "" {
		writeSync(syncPipe, syncInfo{Data: -1, Message: "missing --exec-process-spec"})
		return fmt.Errorf("missing --exec-process-spec")
	}
	runtimeArgs := append([]string{}, a.runtimeArgs...)
	runtimeArgs = append(runtimeArgs, "exec", "--process", a.execProcessSpec, a.containerID)

	// Accept libpod's attach connection (libpod dials before
	// writing the start nonce; the connection waits in the
	// kernel backlog until here).
	conn, err := ln.Accept()
	if err != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("accept attach: %v", err)})
		return fmt.Errorf("accept attach: %w", err)
	}
	defer conn.Close()

	// Spawn through /bin/sh with FIFO redirections (see doCreate).
	stdinFIFO := filepath.Join(a.bundle, "exec.stdin.fifo")
	stdoutFIFO := filepath.Join(a.bundle, "exec.stdout.fifo")
	stderrFIFO := filepath.Join(a.bundle, "exec.stderr.fifo")
	for _, fifo := range []string{stdinFIFO, stdoutFIFO, stderrFIFO} {
		_ = os.Remove(fifo)
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			writeSync(syncPipe, syncInfo{Data: -1, Message: err.Error()})
			return err
		}
		defer os.Remove(fifo)
	}
	// Blocking read-end opens in goroutines (see doCreate: a
	// nonblocking O_RDONLY open does not register a reader with
	// Hurd's fifo translator, breaking guest writes with EPIPE).
	openReadEnd := func(path string) <-chan *os.File {
		ch := make(chan *os.File, 1)
		go func() {
			f, err := os.OpenFile(path, os.O_RDONLY, 0)
			if err != nil {
				ch <- nil
				return
			}
			ch <- f
		}()
		return ch
	}
	stdoutChan := openReadEnd(stdoutFIFO)
	stderrChan := openReadEnd(stderrFIFO)
	quotedArgs := make([]string, 0, len(runtimeArgs)+1)
	quotedArgs = append(quotedArgs, fmt.Sprintf("%q", a.runtime))
	for _, arg := range runtimeArgs {
		quotedArgs = append(quotedArgs, fmt.Sprintf("%q", arg))
	}
	script := fmt.Sprintf("exec %s < %q > %q 2> %q", strings.Join(quotedArgs, " "), stdinFIFO, stdoutFIFO, stderrFIFO)
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = os.Environ()
	sealAllFDs()
	if err := cmd.Start(); err != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: err.Error()})
		return err
	}
	pid := cmd.Process.Pid
	if a.pidFile != "" {
		_ = os.WriteFile(a.pidFile, []byte(strconv.Itoa(pid)), 0o644)
	}
	writeSync(syncPipe, syncInfo{Data: pid})
	// Start the stdin copier BEFORE collecting the output read
	// ends: the shell opens redirections left-to-right, so it
	// blocks opening the stdin read end until our O_WRONLY open
	// rendezvouses, and only then opens the stdout/stderr write
	// ends that stdoutChan/stderrChan wait for. Collecting first
	// deadlocks (verified: exec hangs with the shell midway
	// through redirection setup, runsc never starts).
	go func() {
		w, err := os.OpenFile(stdinFIFO, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		defer w.Close()
		_, _ = io.Copy(w, conn)
	}()
	var stdoutPipe, stderrPipe *os.File
	stdoutPipe, err = collectFIFO(stdoutChan, 30*time.Second)
	if err == nil {
		stderrPipe, err = collectFIFO(stderrChan, 30*time.Second)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("opening exec stdio FIFO read ends failed: %w", err)
	}
	defer stdoutPipe.Close()
	defer stderrPipe.Close()

	// Framed stdio forwarding.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		frameCopy(stdoutPipe, conn, attachPipeStdout)
	}()
	go func() {
		defer wg.Done()
		typ := byte(attachPipeStderr)
		if a.terminal {
			typ = attachPipeStdout
		}
		frameCopy(stderrPipe, conn, typ)
	}()
	waitErr := cmd.Wait()
	code := 0
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = 1
		}
	}
	if code < 0 {
		code = 1
	}
	// Bounded join: if a guest grandchild keeps the stdout FIFO
	// write end open after the exec process exits, frameCopy
	// never sees EOF and an unbounded Wait would hang the
	// session (and libpod's exec cleanup) forever. The exit
	// code is already known; give shuttles a grace period to
	// flush buffered output, then proceed.
	shuttleDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(shuttleDone)
	}()
	select {
	case <-shuttleDone:
	case <-time.After(10 * time.Second):
	}
	writeExitFiles(a, code, waitErr)
	return nil
}

const attachChunkSize = 8192 // conmonAttachBufferSize (8193) minus type byte

func frameCopy(r io.Reader, w io.Writer, typ byte) {
	buf := make([]byte, attachChunkSize)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			msg := make([]byte, 0, n+1)
			msg = append(msg, typ)
			msg = append(msg, buf[:n]...)
			if _, werr := w.Write(msg); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// --- main-container attach socket (create mode) ---

type attachConnSet struct {
	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func (s *attachConnSet) add(c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil {
		s.conns = make(map[net.Conn]struct{})
	}
	s.conns[c] = struct{}{}
}

// remove drops c from the broadcast set WITHOUT closing it. Attach
// clients half-close (CloseWrite) when their stdin ends; removing
// them from the read side must not kill the write side, or output
// produced after stdin EOF never reaches them (`podman run` with
// stdin=/dev/null loses the container's entire output). The
// connection is closed by the shuttle side once the container
// exits (set.closeAll) or when a write fails.
func (s *attachConnSet) remove(c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, c)
}

// closeAll closes every tracked connection. Called by the watcher
// at container exit so clients observe EOF on their read side.
func (s *attachConnSet) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_ = c.Close()
		delete(s.conns, c)
	}
}

// Write implements io.Writer for the shuttle tee: data is already a
// framed attach message (type byte + payload) built by shuttle, so
// it is fanned out verbatim to every attached client. Holding the
// lock across writes serializes frames from stdout/stderr shuttles
// so a frame is never interleaved on a seqpacket socket (one Write
// is one packet, matching libpod's packet-sized reads). Dead
// clients are pruned on write failure so a vanished client cannot
// wedge the broadcast.
func (s *attachConnSet) Write(data []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		if _, err := c.Write(data); err != nil {
			_ = c.Close()
			delete(s.conns, c)
		}
	}
	return len(data), nil
}

func acceptAttachLoop(ln net.Listener, set *attachConnSet) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		set.add(conn)
		go func(c net.Conn) {
			defer set.remove(c)
			buf := make([]byte, 8192)
			for {
				if _, err := c.Read(buf); err != nil {
					return
				}
				// Stdin from attach clients is drained and
				// dropped in create mode: the guest stdin lives
				// in the runsc sandbox (sentry-owned stdio), not
				// on the `runsc create` CLI's stdin, so there is
				// no pipe to forward to yet. Draining prevents
				// `podman attach` with stdin attached from
				// blocking on socket buffer backpressure.
			}
		}(conn)
	}
}
