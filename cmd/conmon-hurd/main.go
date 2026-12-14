//go:build hurd

// Command conmon-hurd is a Go replacement for the C conmon binary,
// implementing exactly the CLI/protocol libpod drives through
// ConmonOCIRuntime (see libpod/oci_conmon_common.go). It exists
// because conmon (C, Linux pidfd/pty based) has no Hurd port, while
// its protocol — argv flags, JSON sync pipe, exit files, attach
// socket — is small and well-defined.
//
// Phase A31 (this file): --version + create skeleton (sync/start
// pipes, pidfile, exit-file writer, stdio shuttle to `runsc
// create`). It execs the real OCI runtime so `podman create`
// reaches runsc and surfaces its error verbatim (stub platform
// until the gVisor machtrap platform lands). Phase C wires
// start/kill/delete/exec/attach semantics against a real sandbox.
//
// See stuff/hurd_plan.md §4 for the design and gating.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const shimVersion = "conmon-hurd 0.1.0-dev (hurd/amd64)"

type syncInfo struct {
	Data    int    `json:"data"`
	Message string `json:"message,omitempty"`
}

type createArgs struct {
	apiVersion   int
	containerID  string
	containerUUID string
	runtime      string
	bundle       string
	pidFile      string
	name         string
	exitDir      string
	persistDir   string
	fullAttach   bool
	runtimeArgs  []string
	syslog       bool
	logLevel     string
	logDriver    string
	terminal     bool
	stdin        bool
	timeout      int
	noNewKeyring bool
	conmonPidFile string
	noPivot      bool
	exitCommand  string
	restore      string
	sdNotifySocket string
}

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v" || os.Args[1] == "--help" || os.Args[1] == "-h") {
		fmt.Println(shimVersion)
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "conmon-hurd: %v\n", err)
		os.Exit(1)
	}
}

func run(argv []string) error {
	args, err := parseCreateArgs(argv)
	if err != nil {
		return err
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
	// Repeated/value flags libpod may send that we accept and
	// mostly ignore in Phase A31 (logged, not fatal).
	var ignored []string
	fs.Func("runtime-arg", "runtime args", func(s string) error { a.runtimeArgs = append(a.runtimeArgs, s); return nil })
	fs.Func("runtime-opt", "runtime opts", func(s string) error { ignored = append(ignored, s); return nil })
	fs.Func("exit-command-arg", "exit command args", func(s string) error { return nil })
	fs.Func("log-tag", "log tag", func(s string) error { return nil })
	fs.Func("log-label", "log labels", func(s string) error { return nil })
	fs.Func("log-size-max", "log size max", func(s string) error { return nil })
	fs.Func("log-max-files", "log max files", func(s string) error { _, _ = strconv.Atoi(s); return nil })
	fs.Bool("log-rotate", false, "")
	fs.Bool("s", false, "")
	if err := fs.Parse(argv); err != nil {
		return nil, fmt.Errorf("parsing conmon args: %w", err)
	}
	_ = ignored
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

func doCreate(a *createArgs) error {
	syncFD := envFD("_OCI_SYNCPIPE")
	startFD := envFD("_OCI_STARTPIPE")
	if syncFD < 0 || startFD < 0 {
		return fmt.Errorf("missing _OCI_SYNCPIPE/_OCI_STARTPIPE (fd %d/%d)", syncFD, startFD)
	}
	syncPipe := os.NewFile(uintptr(syncFD), "syncpipe")
	startPipe := os.NewFile(uintptr(startFD), "startpipe")

	if a.conmonPidFile != "" {
		if err := os.WriteFile(a.conmonPidFile, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			return fmt.Errorf("writing conmon pidfile: %w", err)
		}
	}

	// Wait for libpod's start nonce before touching the runtime,
	// mirroring conmon: create must not race network/cgroup setup
	// that happens-before the nonce write.
	if _, err := readNonce(startPipe); err != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("reading start pipe: %v", err)})
		return err
	}

	runtimeArgs := []string{"create", "--bundle", a.bundle, a.containerID}
	// Forward podman runtime args (e.g. --cgroup-manager disabled)
	// verbatim; runsc accepts-and-ignores cgroup flags on Hurd.
	runtimeArgs = append(runtimeArgs, a.runtimeArgs...)
	if a.pidFile != "" {
		runtimeArgs = append(runtimeArgs, "--pid-file", a.pidFile)
	}

	cmd := exec.Command(a.runtime, runtimeArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	// The container's stdio goes to libpod's log driver via our
	// own stdio in Phase A31; `runsc create` itself is quiet on
	// success. Shuttle via pipes so the exit watcher below can
	// also copy output to the k8s log file when requested.
	logPath := k8sLogPath(a.logDriver)
	var logFile *os.File
	if logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			logFile = f
			defer f.Close()
		}
	}
	stdoutPipe, _ := cmd.StdoutPipe()
	stderrPipe, _ := cmd.StderrPipe()
	stdinPipe, _ := cmd.StdinPipe()
	_ = stdinPipe

	runErr := cmd.Start()
	if runErr != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: runErr.Error()})
		return runErr
	}
	go shuttle(stdoutPipe, os.Stdout, logFile)
	go shuttle(stderrPipe, os.Stderr, logFile)

	pid := cmd.Process.Pid
	if a.pidFile != "" {
		_ = os.WriteFile(a.pidFile, []byte(strconv.Itoa(pid)), 0o644)
	}
	writeSync(syncPipe, syncInfo{Data: pid})

	// Parent (this shim) has forked the runtime shim-child role:
	// conmon proper daemonizes and writes exit files when the
	// container init exits. Here `runsc create` has already
	// returned (it creates but does not wait), so the "container
	// process" whose exit we watch is the runsc sandbox process.
	// Until runsc Phase 3, create fails at `runsc create` and we
	// never reach this wait; the exit watcher is wired for the
	// moment it succeeds: wait the runtime child, then record.
	waitErr := cmd.Wait()
	code := 0
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = 1
		}
	}
	writeExitFiles(a, code)
	// conmon's parent process exits after writing exit files;
	// libpod polls the exit file, not our exit status, beyond
	// the initial cmd.Wait() in createOCIContainer which already
	// returned once the sync pipe delivered the pid. Staying
	// alive here as the watcher is therefore required: block
	// until killed by libpod cleanup if exit files were written
	// synchronously above (Phase A31 create-failure path).
	// For the failure path we must exit promptly so libpod's
	// create fails fast with the sync error already delivered.
	if runErr == nil && code != 0 {
		return nil
	}
	return nil
}

func envFD(name string) int {
	v := os.Getenv(name)
	if v == "" {
		// Fallback: libpod passes sync at preserveFDs+3, start at +4
		// via ExtraFiles; env is always set there. Bare invocations
		// (manual testing) may pass args only.
		return -1
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return -1
	}
	return n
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
	// format: k8s-file:/path/to/log
	const prefix = "k8s-file:"
	if strings.HasPrefix(logDriver, prefix) {
		return strings.TrimPrefix(logDriver, prefix)
	}
	return ""
}

func shuttle(r io.Reader, dst io.Writer, logFile *os.File) {
	if r == nil {
		return
	}
	buf := make([]byte, 8192)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			_, _ = dst.Write(buf[:n])
			if logFile != nil {
				// k8s-file format prefixes each line; Phase A31
				// writes raw (create output is near-empty).
				_, _ = logFile.Write(buf[:n])
			}
		}
		if err != nil {
			return
		}
	}
}

func writeExitFiles(a *createArgs, code int) {
	if a.exitDir != "" {
		p := filepath.Join(a.exitDir, a.containerID)
		_ = os.MkdirAll(filepath.Dir(p), 0o750)
		_ = os.WriteFile(p, []byte(strconv.Itoa(code)), 0o644)
	}
	if a.persistDir != "" {
		_ = os.MkdirAll(a.persistDir, 0o750)
		_ = os.WriteFile(filepath.Join(a.persistDir, "exit"), []byte(strconv.Itoa(code)), 0o644)
	}
	if a.exitCommand != "" {
		// Best-effort: libpod's cleanup command (podman rm etc.).
		parts := strings.Fields(a.exitCommand)
		if len(parts) > 0 {
			cmd := exec.Command(parts[0], parts[1:]...)
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			_ = cmd.Run()
		}
	}
}
