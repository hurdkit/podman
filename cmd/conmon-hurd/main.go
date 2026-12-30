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
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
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
	"unsafe"
)

const shimVersion = "conmon-hurd 0.2.0-dev (hurd/amd64)"

// passthroughLogDriver is the -l value libpod passes for both the
// passthrough and passthrough-tty log drivers (see
// sharedConmonArgs): container stdio goes to the conmon process's
// own stdout/stderr instead of a log file, and `podman logs`
// refuses to read it back by design.
const passthroughLogDriver = "passthrough"

// isPassthrough reports whether this conmon invocation runs in
// passthrough logging mode.
func isPassthrough(a *createArgs) bool {
	return a.logDriver == passthroughLogDriver
}

// ctlHashLen truncates SHA-256 hex digests used to key short
// socket names in /run/libpod/attach (Hurd sun_path is 108 bytes).
const ctlHashLen = 16

// ctlSocketPath is the resize listener path for a bundle. Libpod's
// AttachResize/ExecAttachResize write "1 <height> <width>\n" to
// <bundle>/ctl, so the listener must be reachable at that exact
// path; the bundle path is ~130 bytes and exceeds sun_path, so
// libpod symlinks to a short temp path before dialing (the same
// openUnixSocket trick attach sockets use). The ctl FIFO approach
// this replaces never existed: writes failed ENOENT and the API
// resize endpoints returned 500.
func ctlSocketPath(bundle string) string {
	sum := sha256.Sum256([]byte(bundle))
	return filepath.Join("/run/libpod/attach", "ctl-"+fmt.Sprintf("%x", sum)[:ctlHashLen])
}

// winsizeTarget owns the PTY master a ctl listener resizes. Exec
// sessions must listen before the master exists: libpod's HTTP exec
// attach performs resize-before-start, dialing ctl while this child
// is still blocked in Accept waiting for libpod's attach connection
// -- a rendezvous that deadlocks until the Accept deadline misfires
// the detached self-dial path and the session breaks (verified with
// remote `exec -it`, whose start body carries initial h/w; API
// clients sending neither never blocked). Sizes arriving before the
// master are queued and applied on setMaster.
type winsizeTarget struct {
	mu      sync.Mutex
	master  *os.File
	pending *syscall.Winsize
}

func (t *winsizeTarget) setMaster(m *os.File, logf func(string, ...any)) {
	t.mu.Lock()
	t.master = m
	pending := t.pending
	t.pending = nil
	t.mu.Unlock()
	if pending != nil {
		applyWinsize(m, int(pending.Row), int(pending.Col), logf)
	}
}

func (t *winsizeTarget) apply(height, width int, logf func(string, ...any)) {
	t.mu.Lock()
	master := t.master
	if master == nil {
		t.pending = &syscall.Winsize{Row: uint16(height), Col: uint16(width)}
	}
	t.mu.Unlock()
	if master != nil {
		applyWinsize(master, height, width, logf)
	}
}

// ctlListener serves libpod resize requests for one terminal: each
// accepted connection carries one "1 <height> <width>" line, which
// becomes a TIOCSWINSZ on the PTY master. The sentry forwards
// SIGWINCH to the guest foreground group when the size changes.
func ctlListener(path string, target *winsizeTarget, logf func(string, ...any)) {
	_ = os.Remove(path)
	ln, err := net.Listen("unixpacket", path)
	if err != nil {
		if logf != nil {
			logf("ctl listen %s: %v", path, err)
		}
		return
	}
	if logf != nil {
		logf("ctl listener ready %s", path)
	}
	for {
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		go serveCtlConn(conn, target, logf)
	}
}

// serveCtlConn applies one resize line from libpod. Lines other
// than TIOCSWINSZ (verb 1) are ignored: conmon's ctl protocol has
// more verbs, but resize is the only one libpod emits here.
func serveCtlConn(conn net.Conn, target *winsizeTarget, logf func(string, ...any)) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		return
	}
	var verb, h, w int
	if _, serr := fmt.Sscanf(line, "%d %d %d", &verb, &h, &w); serr != nil || verb != 1 {
		if logf != nil {
			logf("ctl bad line %q", line)
		}
		return
	}
	target.apply(h, w, logf)
}

// applyWinsize issues TIOCSWINSZ on the PTY master. Hurd's
// struct winsize (ws_row, ws_col, ws_xpixel, ws_ypixel —
// syscall.Winsize) has the same field order as Linux, and the
// Hurd TIOCSWINSZ number encodes that struct, so the syscall
// struct can be passed directly.
func applyWinsize(master *os.File, height, width int, logf func(string, ...any)) {
	if master == nil {
		return
	}
	ws := syscall.Winsize{Row: uint16(height), Col: uint16(width)}
	if err := syscall.Ioctl(int(master.Fd()), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws))); err != nil {
		if logf != nil {
			logf("ctl TIOCSWINSZ %dx%d: %v", width, height, err)
		}
		return
	}
	if logf != nil {
		logf("ctl resize %dx%d applied", width, height)
	}
}

const (
	attachPipeStdin  = 1
	attachPipeStdout = 2
	attachPipeStderr = 3
)

type syncInfo struct {
	Data    int    `json:"data"`
	Message string `json:"message,omitempty"`
}

// errSyncReported marks failures already delivered to libpod over the
// sync pipe (Data:-1 + Message). createOCIContainer does cmd.Wait()
// before reading the sync pipe, so exiting non-zero here surfaces only
// the generic "conmon failed: exit status 1" and the Message is lost;
// exiting zero lets readConmonPipeData report the real reason.
var errSyncReported = errors.New("sync-reported failure")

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
	exitDelay       int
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

// exitDelayEnv/exitDelayCmdEnv mark a detached helper spawned by
// writeExitFiles to honor --exit-delay: sleep, then run the exit
// command. The watcher/exec-child that calls writeExitFiles exits
// immediately after, so the delay cannot be an in-process sleep;
// a self re-exec helper outlives it (same pattern as watcherEnv).
// The command is passed NUL-joined in the env var.
const (
	exitDelayEnv    = "_CONMON_HURD_EXIT_DELAY"
	exitDelayCmdEnv = "_CONMON_HURD_EXIT_CMD"
)

// runExitDelayHelper waits out the requested delay, then runs the
// exit command detached (Setsid, stdio inherited). Helper stdio
// was already set by the spawner (passthrough stdout is /dev/null).
func runExitDelayHelper() {
	secs, err := strconv.Atoi(os.Getenv(exitDelayEnv))
	if err != nil || secs <= 0 {
		return
	}
	time.Sleep(time.Duration(secs) * time.Second)
	parts := strings.Split(os.Getenv(exitDelayCmdEnv), "\x00")
	if len(parts) == 0 || parts[0] == "" {
		return
	}
	cmd := exec.Command(parts[0], parts[1:]...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	_ = cmd.Start()
}

func main() {
	if os.Getenv(exitDelayEnv) != "" {
		runExitDelayHelper()
		return
	}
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
		if errors.Is(err, errSyncReported) {
			return
		}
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
	fs.IntVar(&a.exitDelay, "exit-delay", 0, "exit delay")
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

// consoleSocketPathFor is the runsc --console-socket path for a
// terminal container. It must fit Hurd's 108-byte sun_path, so it
// lives beside the attach sockets in /run/libpod/attach.
func consoleSocketPathFor(id string) string {
	if len(id) > 16 {
		id = id[:16]
	}
	return filepath.Join("/run/libpod/attach", "console-"+id)
}

// execConsoleSocketPathFor is the exec-session counterpart.
func execConsoleSocketPathFor(id string) string {
	if len(id) > 16 {
		id = id[:16]
	}
	return filepath.Join("/run/libpod/attach", "exec-console-"+id)
}

// listenConsoleSocket binds the console socket runsc dials
// during terminal create/exec. Callers split listen/recv
// around the spawn (runsc dials mid-create); see
// recvConsoleMaster.
func listenConsoleSocket(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("console socket dir: %w", err)
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("console socket listen %s: %w", path, err)
	}
	return ln, nil
}

func recvConsoleMaster(ln net.Listener) (*os.File, error) {
	if ul, ok := ln.(*net.UnixListener); ok {
		_ = ul.SetDeadline(time.Now().Add(30 * time.Second))
	}
	conn, err := ln.Accept()
	if err != nil {
		return nil, fmt.Errorf("console socket accept: %w", err)
	}
	defer conn.Close()
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, fmt.Errorf("console socket conn is %T, want *net.UnixConn", conn)
	}
	raw, err := uc.File()
	if err != nil {
		return nil, fmt.Errorf("console socket file: %w", err)
	}
	defer raw.Close()
	buf := make([]byte, 64)
	oob := make([]byte, syscall.CmsgSpace(4))
	_, _, _, _, rerr := syscall.Recvmsg(int(raw.Fd()), buf, oob, 0)
	if rerr != nil {
		return nil, fmt.Errorf("console socket recvmsg: %w", rerr)
	}
	msgs, perr := syscall.ParseSocketControlMessage(oob)
	if perr != nil {
		return nil, fmt.Errorf("console socket parse cmsg: %w", perr)
	}
	for _, m := range msgs {
		fds, ferr := syscall.ParseUnixRights(&m)
		if ferr == nil && len(fds) > 0 {
			return os.NewFile(uintptr(fds[0]), "pty-master"), nil
		}
	}
	return nil, fmt.Errorf("console socket: no fd received (msg=%q)", string(buf))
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

// execAcceptTimeout bounds how long runExecChild waits for libpod
// to dial the exec attach socket before concluding detached mode.
const execAcceptTimeout = 10 * time.Second

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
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
//
// Both stream writers share one file handle and one write mutex
// (k8sLogShared): independent O_APPEND opens plus per-writer locks
// let concurrent stdout/stderr lines tear into each other inside
// the file (append positioning is atomic per write(2), but a line
// built from several writes interleaves freely). One handle under
// one lock, one formatted write per line, keeps records whole and
// in a single total order.
type k8sLogWriter struct {
	mu      sync.Mutex
	shared  *k8sLogShared
	stream  string // "stdout" | "stderr"
	pending []byte
}

// k8sLogShared is the cross-stream state for one log file.
type k8sLogShared struct {
	mu sync.Mutex
	f  *os.File
}

var k8sLogSharedByPath sync.Map // path -> *k8sLogShared

func newK8sLogWriter(path, stream string) *k8sLogWriter {
	if path == "" {
		return nil
	}
	if v, ok := k8sLogSharedByPath.Load(path); ok {
		return &k8sLogWriter{shared: v.(*k8sLogShared), stream: stream}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil
	}
	shared := &k8sLogShared{f: f}
	if v, loaded := k8sLogSharedByPath.LoadOrStore(path, shared); loaded {
		// Lost a race with a concurrent opener (watchdog paths do
		// not open concurrently today, but stay correct if they do).
		_ = f.Close()
		shared = v.(*k8sLogShared)
	}
	return &k8sLogWriter{shared: shared, stream: stream}
}

func (w *k8sLogWriter) Close() {
	if w != nil && w.shared != nil {
		w.flushPending()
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
	// Format into one buffer, then a single write under the shared
	// lock: Fprintf directly to the shared file could still split
	// timestamp/stream/payload across interleaved writes.
	buf := fmt.Sprintf("%s %s %s %s\n", ts, w.stream, typ, line)
	w.shared.mu.Lock()
	_, _ = w.shared.f.WriteString(buf)
	w.shared.mu.Unlock()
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
			if dst != nil {
				_, _ = dst.Write(chunk)
			}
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
			// Passthrough exception: watcher stdout IS the
			// user's terminal there, and `podman cleanup`
			// prints the container ID to stdout, which would
			// append a spurious ID line to guest output
			// (verified boot100). Detach stdout to /dev/null
			// in passthrough mode; stderr still inherits.
			cmd := exec.Command(parts[0], parts[1:]...)
			if isPassthrough(a) {
				if dn, derr := os.OpenFile(os.DevNull, os.O_RDWR, 0); derr == nil {
					defer dn.Close()
					cmd.Stdout = dn
				} else {
					cmd.Stdout = os.Stdout
				}
			} else {
				cmd.Stdout = os.Stdout
			}
			cmd.Stderr = os.Stderr
			// The watcher runs with watcherEnv/execEnv set in
			// its own environment (see spawnWatcher/runExecChild);
			// the exit command is a fresh `podman ... cleanup`
			// that will spawn a NEW conmon parent. If those
			// markers leak into its environment, the new conmon
			// parent enters watcher/exec-child mode in main(),
			// never performs the create handshake, and cleanup
			// wedges forever waiting for sync data (verified:
			// restart cleanup hung in readConmonPipeData, child
			// in runWatcher with no state polls). Strip both.
			env := []string{}
			for _, e := range os.Environ() {
				if strings.HasPrefix(e, watcherEnv+"=") || strings.HasPrefix(e, execEnv+"=") {
					continue
				}
				env = append(env, e)
			}
			cmd.Env = env
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			// Honor --exit-delay: libpod passes a delay before
			// conmon runs the cleanup exit command, so finished
			// exec sessions remain inspectable/removable by
			// clients (Docker semantics). Without it, cleanup
			// removes the session immediately and the remote
			// client fails with "no exec session found" instead
			// of reporting the exit code (boot109). This process
			// exits right after writeExitFiles, so the delay
			// runs in a detached self re-exec helper.
			if a.exitDelay > 0 {
				delayEnv := append([]string{}, env...)
				delayEnv = append(delayEnv,
					exitDelayEnv+"="+strconv.Itoa(a.exitDelay),
					exitDelayCmdEnv+"="+strings.Join(parts, "\x00"),
				)
				// Passthrough stdout detachment must carry over:
				// the delayed helper inherits our stdout, which
				// in passthrough mode is the user terminal, so
				// point it at /dev/null exactly as above.
				helper := exec.Command(os.Args[0])
				helper.Env = delayEnv
				helper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
				if isPassthrough(a) {
					if dn, derr := os.OpenFile(os.DevNull, os.O_RDWR, 0); derr == nil {
						defer dn.Close()
						helper.Stdout = dn
					} else {
						helper.Stdout = os.Stdout
					}
				} else {
					helper.Stdout = os.Stdout
				}
				helper.Stderr = os.Stderr
				_ = helper.Start()
			} else {
				_ = cmd.Start()
			}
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
	// The watcher outlives the parent conmon by the container's
	// whole life. Inheriting os.Stdout/os.Stderr here hands it
	// libpod's stdio pipes (stderr is a capture buffer for
	// terminal creates): a single write-end holder keeps
	// cmd.Wait's copy goroutines blocked after the parent
	// exits, so create never completes (boot91 wedge). The
	// watcher logs to watcher.log and never writes control
	// output to stdout, so detach both to /dev/null at spawn;
	// runWatcher additionally redirects stderr to watcher.log
	// for goroutine dumps. Passthrough mode is the exception:
	// guest stdio IS the conmon's stdout by design, and libpod
	// wires that to the user's terminal, so the watcher must
	// inherit it or passthrough output is silently discarded.
	passthrough := false
	for i, arg := range argv {
		if arg == "-l" && i+1 < len(argv) && argv[i+1] == passthroughLogDriver {
			passthrough = true
		}
		if strings.HasPrefix(arg, "-l="+passthroughLogDriver) {
			passthrough = true
		}
	}
	if passthrough {
		cmd.Stdout = os.Stdout
		// Stdin too: in passthrough mode libpod's stdin is the
		// guest's stdin (fleet-wide fd inheritance upstream).
		// runWatcher pumps it into the guest stdin FIFO/PTY;
		// without inheritance the guest reads an empty FIFO
		// forever (boot100: passthrough -i cat wedged).
		cmd.Stdin = os.Stdin
		if dn, derr := os.OpenFile(os.DevNull, os.O_RDWR, 0); derr == nil {
			defer dn.Close()
			cmd.Stderr = dn
		} else {
			cmd.Stderr = os.Stderr
		}
	} else if dn, derr := os.OpenFile(os.DevNull, os.O_RDWR, 0); derr == nil {
		defer dn.Close()
		cmd.Stdout = dn
		cmd.Stderr = dn
	} else {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Nil slots would occupy fd numbers with /dev/null in Go's
	// ExtraFiles handling; substitute a closed devnull for absent
	// ends (terminal mode has no FIFO ends) so fd numbering holds.
	extra := make([]*os.File, len(stdioReadEnds))
	devnull, _ := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	for i, f := range stdioReadEnds {
		if f != nil {
			extra[i] = f
		} else if devnull != nil {
			extra[i] = devnull
		}
	}
	defer func() {
		if devnull != nil {
			devnull.Close()
		}
	}()
	cmd.ExtraFiles = extra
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
func waitForContainerExit(a *createArgs, onWaitStart func()) (int, error) {
	// Forward libpod's runtime args verbatim: they are global flags
	// (--log/--log-format/--root/--cgroup-manager...) and must precede
	// the verb, exactly as in doCreate, so wait agrees with create on
	// the sandbox store and log destination. Filtering by prefix
	// would break value pairs split across tokens (e.g. "--log" and
	// its path are separate --runtime-arg values).
	run := func(verb string) ([]byte, error) {
		args := append([]string{}, a.runtimeArgs...)
		args = append(args, verb, a.containerID)
		// Spawn through /bin/sh like doCreate does for the
		// runtime CLI, avoiding Go's forkExec in this
		// multithreaded watcher (its Hurd helper thread
		// wedges intermittently once FIFO-reader goroutines
		// block; verified by gdb on restart watchers).
		// Crucially, do NOT use cmd.Output()/Wait(): on Hurd,
		// Go's Wait4 for a short-lived child can block forever
		// in proc_wait for an already-reaped pid (verified:
		// watcher stuck in wait4, child pid long dead,
		// `runsc wait` output never collected, restart never
		// progresses). Instead: Start the child, read its
		// stdout pipe to EOF (EOF means the child exited and
		// closed the pipe; no wait4 needed for output), then
		// reap best-effort with a bounded WNOHANG poll and
		// never block on it. The process exit code is only
		// needed to distinguish success from failure of
		// `state`; for `wait` the JSON exitStatus carries the
		// result. A leftover zombie is reaped by init
		// eventually and is harmless for the watcher's
		// lifetime; correctness never depends on wait4.
		quoted := make([]string, 0, len(args)+1)
		quoted = append(quoted, fmt.Sprintf("%q", a.runtime))
		for _, arg := range args {
			quoted = append(quoted, fmt.Sprintf("%q", arg))
		}
		cmd := exec.Command("/bin/sh", "-c", "exec "+strings.Join(quoted, " "))
		cmd.Env = os.Environ()
		stdoutPipe, perr := cmd.StdoutPipe()
		if perr != nil {
			return nil, perr
		}
		var stderrBuf bytes.Buffer
		cmd.Stderr = &stderrBuf
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		pid := cmd.Process.Pid
		out, rerr := io.ReadAll(stdoutPipe)
		if rerr != nil {
			return out, fmt.Errorf("reading %s output: %w (stderr: %s)", verb, rerr, strings.TrimSpace(stderrBuf.String()))
		}
		// Reap without blocking: poll WNOHANG briefly. If the
		// child has not exited yet (pipe EOF raced ahead of
		// exit notification), keep polling a little; never
		// wait forever. Success is signaled by a parsed
		// result on the caller side; here, a child that
		// closed stdout with output is treated as success
		// unless the reap poll reports a nonzero exit.
		exitCode := 0
		reaped := false
		for i := 0; i < 200; i++ {
			var ws syscall.WaitStatus
			var ru syscall.Rusage
			wpid, werr := syscall.Wait4(pid, &ws, syscall.WNOHANG, &ru)
			if werr != nil {
				// ECHILD etc: already reaped elsewhere.
				reaped = true
				break
			}
			if wpid == pid {
				reaped = true
				if ws.Exited() {
					exitCode = ws.ExitStatus()
				} else if ws.Signaled() {
					exitCode = 128 + int(ws.Signal())
				}
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = reaped
		if exitCode != 0 {
			return out, fmt.Errorf("exit status %d (stderr: %s)", exitCode, strings.TrimSpace(stderrBuf.String()))
		}
		return out, nil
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

	// On restart the pidfile still holds the previous sandbox pid
	// until the new runsc create overwrites it during boot, and the
	// watcher is spawned immediately after create returns. Reading
	// the pid once at watcher start therefore captures a dead pid
	// (previous sandbox), and the alive() gate below then aborts
	// on the first transient state RPC failure ("sandbox died
	// before running was observed: exit status 128") even though
	// the new sandbox is alive. Refresh the pid from the pidfile
	// on every poll iteration while it is dead: state answering
	// at all proves the sandbox is alive; the refreshed pid only
	// matters for the dead-sandbox fallback, so prefer a live one
	// when the file has updated.
	refreshSandboxPid := func() int {
		if a.pidFile == "" {
			return sandboxPid
		}
		if b, err := os.ReadFile(a.pidFile); err == nil {
			if p, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && p > 0 {
				return p
			}
		}
		return sandboxPid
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
	pollN := 0
	// Consecutive dead-pid + failed-state polls tolerated before
	// declaring the sandbox dead. On restart the previous sandbox's
	// teardown (cleanupRuntime's runsc delete) races the new
	// sandbox's boot: state RPCs fail with exit 128 ("file does not
	// exist" from FetchSpec against the half-deleted store entry)
	// while the pidfile still names the dead predecessor. The new
	// sandbox only becomes queryable once cleanup finishes and its
	// own create lands, tens of seconds later. Aborting on the first
	// such poll lies to libpod (exit 1, no restart progress) and
	// leaves the cleanup process wedged against the DB. Count
	// matching failures; a single successful state answer (any
	// status) or a live refreshed pid resets the counter.
	deadStreak := 0
	const maxDeadStreak = 240 // ~60s at 250ms polls plus RPC latency
	for time.Now().Before(deadline) {
		pollN++
		out, err := run("state")
		if err == nil {
			deadStreak = 0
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
			if pollN <= 3 || pollN%40 == 0 {
				wlog("state poll %d: status=%q alive=%v sandboxPid=%d", pollN, string(out), alive(), sandboxPid)
			}
		} else {
			// Refresh the pid from the pidfile: on restart it
			// updates to the new sandbox once create writes it.
			if p := refreshSandboxPid(); p != sandboxPid {
				sandboxPid = p
				wlog("state poll failed, refreshed sandbox pid to %d (alive=%v)", sandboxPid, alive())
			}
			if alive() {
				deadStreak = 0
			} else {
				deadStreak++
				if pollN <= 3 || deadStreak%40 == 0 {
					wlog("state poll %d failed, sandbox pid dead (streak %d): %v", pollN, deadStreak, err)
				}
				if deadStreak >= maxDeadStreak {
					wlog("state poll failed and sandbox dead after %d polls: %v", pollN, err)
					return 1, fmt.Errorf("sandbox died before running was observed: %v", err)
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return 1, fmt.Errorf("timed out waiting for container to run")

waitNow:
	if onWaitStart != nil {
		onWaitStart()
	}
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
			// Same stale-pid refresh as phase 1: a dead pidfile
			// value must not short-circuit a live sandbox.
			sandboxPid = refreshSandboxPid()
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
	// Parent-side forensics: the parent's stderr goes to the
	// spawning podman's stderr, which for the detached
	// exit-command cleanup invocation is inherited from the
	// previous watcher (a pipe with no reader), so early-exit
	// reasons vanish. Mirror lifecycle milestones to
	// <bundle>/watcher.log (same file the watcher uses) so a
	// parent that dies before writing sync data leaves a trace.
	watcherLogInit(a.bundle)
	watcherLogf("parent start pid=%d syncFD=%s startFD=%s", os.Getpid(), os.Getenv("_OCI_SYNCPIPE"), os.Getenv("_OCI_STARTPIPE"))
	defer func() {
		if r := recover(); r != nil {
			watcherLogf("parent PANIC: %v", r)
			panic(r)
		}
	}()
	syncFD := envFD("_OCI_SYNCPIPE")
	startFD := envFD("_OCI_STARTPIPE")
	if syncFD < 0 || startFD < 0 {
		watcherLogf("parent missing sync/start fds syncFD=%d startFD=%d", syncFD, startFD)
		return fmt.Errorf("missing _OCI_SYNCPIPE/_OCI_STARTPIPE (fd %d/%d)", syncFD, startFD)
	}
	syncPipe := relocateInheritedFD(os.NewFile(uintptr(syncFD), "syncpipe"))
	startPipe := relocateInheritedFD(os.NewFile(uintptr(startFD), "startpipe"))

	// Terminal mode is served by runsc's console-socket path over
	// legacy BSD pty pairs (runsc/console/console_hurd.go). The
	// parent listens on the console socket, receives the PTY
	// master fd runsc donates, and inherits it to the watcher,
	// which shuttles it to attach clients (moderated below). The
	// FIFO stdio topology is skipped in terminal mode: guest
	// stdin/stdout/stderr all ride the single PTY.
	var consoleLn net.Listener
	var consoleMaster *os.File
	if a.terminal {
		ln, lerr := listenConsoleSocket(consoleSocketPathFor(a.containerID))
		if lerr != nil {
			writeSync(syncPipe, syncInfo{Data: -1, Message: lerr.Error()})
			return errSyncReported
		}
		consoleLn = ln
		defer consoleLn.Close()
		defer os.Remove(consoleSocketPathFor(a.containerID))
		// Libpod AttachResize opens <bundle>/ctl (a FIFO under C
		// conmon) and writes "1 <h> <w>". The bundle path exceeds
		// Hurd's 108-byte sun_path, so the listener lives at a
		// short hashed path and <bundle>/ctl is a symlink to it:
		// libpod dials through the symlink with its temp-path
		// trick. The watcher owns the PTY master from spawn on,
		// so the listener starts there; this parent-side symlink
		// plus the socket file appear from watcher start (attach
		// clients connect after create returns, so no gap).
		ctlPath := ctlSocketPath(a.bundle)
		ctlLink := filepath.Join(a.bundle, "ctl")
		_ = os.Remove(ctlLink)
		if lerr := os.Symlink(ctlPath, ctlLink); lerr != nil {
			watcherLogf("parent ctl symlink %s -> %s: %v", ctlLink, ctlPath, lerr)
		} else {
			watcherLogf("parent ctl symlink %s -> %s bundle=%s", ctlLink, ctlPath, a.bundle)
		}
		defer func() {
			_ = os.Remove(ctlLink)
			_ = os.Remove(ctlPath)
		}()
	}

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
	if err := os.MkdirAll(filepath.Dir(attachSockPath), 0o750); err != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: err.Error()})
		return err
	}
	if err := os.Remove(attachSockPath); err != nil && !os.IsNotExist(err) {
		watcherLogf("parent remove attach sock %s: %v", attachSockPath, err)
		writeSync(syncPipe, syncInfo{Data: -1, Message: err.Error()})
		return err
	}
	// libpod dials the attach socket as unixpacket (SOCK_SEQPACKET,
	// matching the C conmon); Hurd pflocal rejects stream<->packet
	// connects with ENOTSUP (verified by probe), so a stream
	// listener here silently breaks every attach.
	attachLn, err := net.Listen("unixpacket", attachSockPath)
	if err != nil {
		watcherLogf("parent listen attach %s: %v", attachSockPath, err)
		writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("listen attach: %v", err)})
		return err
	}
	watcherLogf("parent attach listener ready %s", attachSockPath)
	// No deferred Close: the parent hands the listener to the
	// watcher via ExtraFiles and exits; closing here is harmless
	// for the fd (dup lives on) but a Close that also unlinks or
	// resets state could kill the inherited socket. The watcher
	// owns the listener for the container's life.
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
	if a.terminal {
		runtimeArgs = append(runtimeArgs, "--console-socket", consoleSocketPathFor(a.containerID))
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
	stdinFIFO := filepath.Join(a.bundle, "stdio.stdin.fifo")
	// Terminal mode: guest stdio rides the PTY, not the FIFOs. The
	// shell spawn below is skipped entirely (runsc create via Go
	// exec with stdio detached); the watcher inherits the PTY
	// master (ExtraFiles fd 7) and shuttles it. FIFO paths stay
	// defined for the watcher cleanup removes (no-ops if absent).
	// NB: do not remove the FIFOs here: the parent exits right after
	// spawning the watcher, which owns them from inherited read
	// ends; the watcher removes the paths when the container exits.
	if !a.terminal {
		for _, fifo := range []string{stdoutFIFO, stderrFIFO, stdinFIFO} {
			_ = os.Remove(fifo)
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("mkfifo %s: %v", fifo, err)})
				return err
			}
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
	var stdoutRChan, stderrRChan <-chan *os.File
	if !a.terminal {
		stdoutRChan = openReadEnd(stdoutFIFO)
		stderrRChan = openReadEnd(stderrFIFO)
	}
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
	// Guest stdin is the create CLI's stdin (donated to the sentry as
	// stdio fd 0), so redirect it from the stdin FIFO opened O_WRONLY
	// by... the shell blocks opening the read end until a writer
	// opens. The writer is the watcher (fds via ExtraFiles, see
	// spawnWatcher): it holds the write end for the container's life
	// and forwards attach-client frames into it. The parent cannot
	// hold it open instead: it exits milliseconds after create, and
	// closing the sole write end would EOF the guest's stdin
	// immediately (and a by-path reopen in the watcher risks the
	// fifo-translator hang seen for read ends). Instead the watcher
	// opens O_WRONLY by path right after spawn; that open rendezvouses
	// with the shell's read-end open if create is still in setup, or
	// succeeds immediately against an already-open read end if the
	// sentry already holds it. Order matters: `<` first so the shell
	// cannot create the sandbox with a dangling stdin.
	var cmd *exec.Cmd
	if a.terminal {
		// Terminal mode: no FIFO redirections. runsc allocates
		// the PTY pair itself (console.NewWithSocket dials our
		// console socket and donates the master); guest stdio
		// rides the slave. Spawn the CLI directly with stdio
		// detached: Go-exec's stdio donation corruption (see
		// below) does not apply because the sentry never
		// inherits our stdio fds in this mode.
		cmd = exec.Command(a.runtime, runtimeArgs...)
		cmd.Env = os.Environ()
		// Detach stdio explicitly: a nil field inherits this
		// process's fds 0/1/2, and fd 2 here is libpod's
		// terminal stderr capture pipe. The pipe write-end
		// would leak CLI -> gofer -> sentry (both daemons live
		// as long as the container), so libpod's cmd.Wait copy
		// goroutine never sees EOF and create never completes
		// (boot91 wedge; same class as the watcher detach in
		// runWatcher). runsc diagnostics go to --log, guest
		// stdio rides the PTY, so nothing needs these fds.
		if dn, derr := os.OpenFile(os.DevNull, os.O_RDWR, 0); derr == nil {
			defer dn.Close()
			cmd.Stdin = dn
			cmd.Stdout = dn
			cmd.Stderr = dn
		}
	} else {
		script := fmt.Sprintf("exec %s < %q > %q 2> %q", strings.Join(quotedArgs, " "), stdinFIFO, stdoutFIFO, stderrFIFO)
		cmd = exec.Command("/bin/sh", "-c", script)
		cmd.Env = os.Environ()
		cmd.Stdin = nil // create consumes no stdin itself; guest stdin is the FIFO via runsc
	}

	sealAllFDs()

	// Hold the stdin FIFO write end open in the parent through
	// create: the shell's `<` redirection is a blocking O_RDONLY
	// open that needs a writer to rendezvous, and the parent is the
	// only process that exists at that point (the watcher is spawned
	// after create returns). The open itself is the rendezvous
	// signal; no data flows yet. The write end is inherited by the
	// watcher (ExtraFiles fd 6) so guest stdin never sees EOF at
	// the handoff: the watcher is the sole writer from then on,
	// forwarding attach-client frames (see acceptAttachStdin).
	// Opened O_WRONLY|O_NONBLOCK first then cleared would also work,
	// but a plain blocking open in a goroutine mirrors the read-end
	// pattern and avoids ENXIO handling; the shell side guarantees
	// the rendezvous counterpart.
	//
	// ORDERING (guest-EOF correctness): the writer open MUST happen
	// strictly AFTER cmd.Start() spawns the shell. If the write end
	// exists at shell exec time it leaks through the
	// shell->runsc CLI->prewarmer->sentry inheritance chain (the
	// sentry then holds a stdin writer for the container's whole
	// life and Hurd's fifo translator never reports EOF to the
	// guest even after every shim-side writer closes; verified by
	// elimination: killing watcher/wait/gofer left the FIFO
	// writer-counted, only the sentry remained). Spawning first is
	// safe: the shell blocks in its `< fifo` open until our writer
	// opens, completing the rendezvous; sealAllFDs above already
	// ran, and the writer is sealed immediately after open so no
	// later spawn (watcher, runtime CLI) inherits it either.
	runErr := cmd.Start()
	if runErr != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: runErr.Error()})
		return runErr
	}
	var stdinW *os.File
	if !a.terminal {
		stdinWChan := make(chan *os.File, 1)
		go func() {
			w, werr := os.OpenFile(stdinFIFO, os.O_WRONLY, 0)
			if werr != nil {
				stdinWChan <- nil
				return
			}
			stdinWChan <- w
		}()
		select {
		case stdinW = <-stdinWChan:
		case <-time.After(30 * time.Second):
		}
		if stdinW == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			writeSync(syncPipe, syncInfo{Data: -1, Message: "opening stdin FIFO write end failed"})
			return fmt.Errorf("opening stdin FIFO write end failed")
		}
		sealInheritedFD(stdinW)
		defer stdinW.Close()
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

	if a.terminal {
		// runsc dials the console socket during create and waits
		// for our accept before proceeding; receive the master
		// now (bounded) so create can finish. Failure here means
		// no console: kill create and report honestly.
		master, merr := recvConsoleMaster(consoleLn)
		if merr != nil {
			_ = cmd.Process.Kill()
			writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("console socket: %v", merr)})
			return merr
		}
		consoleMaster = master
		defer consoleMaster.Close()
		watcherLogf("parent received PTY master fd=%d", master.Fd())
	}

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
	// ExtraFiles order is the watcher's fd contract: stdinW is fd 6
	// (after stdoutR=3, stderrR=4, attachLnFile=5); see runWatcher.
	// Terminal mode appends the PTY master as fd 7 (nil slots keep
	// numbering stable in both modes).
	watcherPID, err := spawnWatcher(os.Args[1:], stdoutR, stderrR, attachLnFile, stdinW, consoleMaster)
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
// On restart the pidfile still holds the previous sandbox pid
// (always dead) until this create overwrites it, so a present-but-
// dead value is not this run's pid: keep polling until the value
// changes to a live pid. Accepting the stale value made libpod
// store a dead container pid and the watcher's alive() gate abort
// on the first transient state RPC failure.
func readSandboxPid(pidFile string, cmd *exec.Cmd) (int, error) {
	if pidFile == "" {
		return cmd.Process.Pid, nil
	}
	stale := 0
	if b, err := os.ReadFile(pidFile); err == nil {
		stale, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		b, err := os.ReadFile(pidFile)
		if err == nil {
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && pid > 0 && pid != stale {
				return pid, nil
			}
		}
		if time.Now().After(deadline) {
			// Fall back to whatever is in the file (fresh
			// boots have no stale value; the live check above
			// already covers changed values).
			if b, err := os.ReadFile(pidFile); err == nil {
				if pid, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && pid > 0 {
					return pid, nil
				}
			}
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

// redirectStderrToWatcherLog points this process's stderr at
// watcher.log so goroutine dumps (e.g. SIGQUIT) reach a file
// instead of the pipe libpod reads terminal-conmon diagnostics
// from, where nobody drains it after the parent exits.
//
// The dup is required, not cosmetic: libpod's cmd.Wait drains
// conmon's stderr through a copy goroutine that finishes only
// at EOF, and a long-lived holder of that pipe write-end
// (this watcher) keeps Wait blocked forever (boot90/91 wedge:
// create never completes because the terminal watcher's
// inherited stderr never closes). Dup2 onto /dev/null would
// also break the Wait, but losing the diagnostics to
// watcher.log keeps them recoverable.
func redirectStderrToWatcherLog() {
	f, err := os.OpenFile(watcherLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_ = syscall.Dup2(int(f.Fd()), int(os.Stderr.Fd()))
}

func devNullFd() uintptr {
	f, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return 0
	}
	return f.Fd()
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

	// A terminal create gives this process pipe write-ends for
	// stderr (libpod captures create diagnostics in a buffer and
	// cmd.Wait drains it concurrently) and stdout (os.Stdout,
	// always a pipe under the harness). The parent exits, but
	// this watcher lives for the container: holding either pipe
	// open keeps libpod's copy goroutines blocked, so cmd.Wait
	// never returns and create never completes (boot90/91
	// wedge). Detach both fds from those pipes before anything
	// else; diagnostics go to watcher.log, and control output
	// never goes to stdout by design.
	passthrough := isPassthrough(a)
	if a.terminal && !passthrough {
		watcherLogInit(a.bundle)
		redirectStderrToWatcherLog()
		_ = syscall.Dup2(int(devNullFd()), int(os.Stdout.Fd()))
	} else if passthrough {
		// Passthrough mode: libpod wires this process's stdout
		// to the user's terminal and this watcher's guest stdio
		// must land there (C conmon semantics). Stderr stays on
		// watcher.log for goroutine dumps; stdout is guest data,
		// so keep fd 1 and never write diagnostics to it.
		watcherLogInit(a.bundle)
		redirectStderrToWatcherLog()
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
	// guest process. Attach clients write framed stdin (type byte
	// AttachPipeStdin + payload) on the same socket; the accept loop
	// strips the framing and writes payloads to the stdin FIFO write
	// end inherited from the parent (ExtraFiles fd 6, see doCreate).
	// With no client connected the FIFO simply holds no data; the
	// write end staying open keeps guest reads blocking instead of
	// returning EOF (matching a terminal/pipe with no writer EOF
	// semantics the guest expects for interactive stdin).
	var stdinW *attachStdinWriter
	if a.terminal {
		// PTY master arrives as ExtraFiles fd 7 (see doCreate);
		// adopt it as the stdin writer. Path is empty: no FIFO
		// reopen exists for a PTY (clientDisconnected must not
		// close it mid-session; see acceptAttachLoop terminal
		// handling in the drain goroutine).
		stdinW = newAttachStdinWriter("", nil)
	} else {
		stdinW = newAttachStdinWriter(filepath.Join(a.bundle, "stdio.stdin.fifo"), os.NewFile(6, "watcher-stdio.stdin.fifo"))
	}
	// Dedup stray stdin-FIFO writer fds in this process. Verified
	// by gdb inode scan: the watcher held a SECOND O_WRONLY fd to
	// stdio.stdin.fifo (fd 15) besides the adopted fd 6, so closing
	// fd 6 at client disconnect never dropped the FIFO writer count
	// and the guest never observed EOF (attached `cat` hung after
	// printing; fifostate poll stayed not-ready with watcher, wait
	// child, and gofer all killed — the watcher dup was the holder
	// in that container). The dup's origin is unclear (Go runtime
	// file registration paths dup inherited fds in some cases);
	// close every other fd referencing the FIFO inode now, before
	// the accept loop starts. Runs before any client connects, so
	// no live writer is disturbed: fd 6 remains the sole writer.
	if !a.terminal {
		closeStrayStdinFDs(stdinW.path, 6)
	}
	// NOTE: acceptAttachLoop is deliberately NOT started here.
	// waitForContainerExit below execs the runtime CLI
	// (`runsc state`/`wait`) via Go's forkExec, whose Hurd helper
	// (go_hurd_fork_exec) spawns a worker pthread and joins it.
	// Once this process has a goroutine blocked in Accept on the
	// inherited listener, that pthread_create deadlocks (worker
	// never scheduled: verified by gdb on restart watchers --
	// main goroutine parked in pthread_join, no worker thread
	// visible, shuttle goroutines blocked on FIFO reads). Fresh
	// watchers poll successfully because the first state polls
	// race ahead of the accept goroutine blocking; restart
	// watchers reliably wedge. The accept loop therefore starts
	// only after waitForContainerExit returns its first
	// observation... except wait must keep execing for the whole
	// container life, so instead the loop starts in a deferred
	// goroutine launched here but gated: see startAccept below.
	// Simplest correct ordering: start accept only after the
	// FIRST successful state observation inside
	// waitForContainerExit is impossible (it runs to completion),
	// so run waitForContainerExit in a goroutine and start the
	// accept loop after spawning it only once its first exec has
	// completed -- approximated by starting accept from a helper
	// that first performs one warm-up state exec synchronously
	// here (before any Accept goroutine exists), then accepts.
	// The warm-up exec proves forkExec works in this process;
	// subsequent execs from the wait goroutine still go through
	// forkExec but by then an Accept goroutine exists... which
	// is the wedge condition. Therefore: do NOT start accept
	// until waitForContainerExit has fully returned is also
	// wrong (attach clients during the run would never be
	// served). Resolution: keep accept unstarted during phase-1
	// polling, start it when phase 2 (blocking wait) begins --
	// implemented via the onWaitStart callback threaded through
	// waitForContainerExit. Phase-2 execs still race accept;
	// empirically the wedge needs the worker pthread blocked at
	// create time under load from blocked readers; phase-2's
	// single long-running wait exec is spawned while shuttles
	// block on FIFOs already in the fresh case without wedging,
	// so accept-after-phase1 should match the proven fresh path.
	var acceptOnce sync.Once
	startAccept := func() {
		acceptOnce.Do(func() { go acceptAttachLoop(ln, attachConns, stdinW) })
	}
	_ = startAccept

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
	// The watcher inherits the parent conmon's stdout/stderr, which
	// libpod wires to the user's terminal (or harness file). Writing
	// shuttle output there AND to the attach tee doubles every line
	// for attached clients: libpod renders the tee copy while the
	// direct copy lands alongside it. The C conmon never writes
	// container stdio to its own stdout except in passthrough mode;
	// attached output goes over the attach socket only. Detached
	// runs have no attach client, but their output is read back via
	// `podman logs` from the k8s log file, so the direct copy is
	// unnecessary there too. Pass nil dst: logW + tee carry output.
	// Passthrough mode is the exception: no k8s log file exists
	// (k8sLogPath is empty, logW nil) and libpod refuses attach,
	// so os.Stdout/os.Stderr are the only destination and guest
	// output must go there or it is silently discarded (verified:
	// `--log-driver passthrough` runs printed nothing).
	var ptOut, ptErr io.Writer
	if passthrough {
		ptOut = os.Stdout
		if a.terminal {
			// Combined PTY stream: stdout only, matching the
			// single-stream attach framing.
			ptErr = nil
		} else {
			ptErr = os.Stdout
		}
	}
	var shuttleWG sync.WaitGroup
	if a.terminal {
		// PTY master (ExtraFiles fd 7): one shuttle for the
		// combined stream (framed as stdout, matching C conmon
		// TTY mode and libpod's reader) plus a stdin pump from
		// the attach drain path. stdinW here wraps the master
		// directly (no FIFO, no reopen semantics: close = guest
		// session end). k8s log gets the raw stream via the
		// stdout writer; `podman logs` on a TTY container is
		// best-effort by nature.
		master := os.NewFile(7, "watcher-pty-master")
		stdinW.w = master
		// Serve libpod resize requests (see ctlListener) for the
		// container's life. Started before sealAllFDs so the
		// listener fd is sealed against runtime CLI spawns.
		// The <bundle>/ctl symlink is (re)created here as well as
		// in the parent: libpod's init/refresh path calls
		// removeConmonFiles after create returns, deleting the
		// parent's symlink (verified: symlink logged at create,
		// absent while running). The watcher outlives that, so
		// recreating here makes the listener reachable for the
		// container's life.
		{
			ctlPath := ctlSocketPath(a.bundle)
			ctlLink := filepath.Join(a.bundle, "ctl")
			_ = os.Remove(ctlLink)
			if serr := os.Symlink(ctlPath, ctlLink); serr != nil {
				watcherLogf("watcher ctl symlink %s -> %s: %v", ctlLink, ctlPath, serr)
			}
		}
		winsizeTgt := &winsizeTarget{}
		winsizeTgt.setMaster(master, watcherLogf)
		go ctlListener(ctlSocketPath(a.bundle), winsizeTgt, watcherLogf)
		shuttleWG.Add(1)
		go func() {
			defer shuttleWG.Done()
			defer master.Close()
			shuttle(master, ptOut, stdoutLog, attachConns, attachPipeStdout)
		}()
		watcherLog("watcher terminal PTY shuttle started")
	} else {
		for _, spec := range []struct {
			fd   uintptr
			name string
			typ  byte
			tee  io.Writer
			logW io.Writer
			dst  io.Writer
		}{
			{3, "stdio.stdout.fifo", attachPipeStdout, stdoutTee, stdoutLog, ptOut},
			{4, "stdio.stderr.fifo", attachPipeStderr, stderrTee, stderrLog, ptErr},
		} {
			f := os.NewFile(spec.fd, "watcher-"+spec.name)
			shuttleWG.Add(1)
			go func(f *os.File, typ byte, tee, logW, dst io.Writer) {
				defer shuttleWG.Done()
				defer f.Close()
				shuttle(f, dst, logW, tee, typ)
			}(f, spec.typ, spec.tee, spec.logW, spec.dst)
		}
	}

	// Passthrough stdin pump: libpod refuses attach in
	// passthrough mode, so this process's stdin (inherited at
	// spawn, see spawnWatcher) is the only guest-input source.
	// Without it a passthrough -i guest blocks forever on an
	// empty FIFO (boot100 wedge). EOF closes the FIFO writer
	// (clientDisconnected semantics) so the guest reader sees
	// EOF; terminal mode keeps the PTY master open (no EOF
	// concept, session ends via guest exit or stop).
	if passthrough && (a.stdin || a.terminal) {
		go func() {
			buf := make([]byte, 8192)
			for {
				n, rerr := os.Stdin.Read(buf)
				if n > 0 {
					if _, werr := stdinW.write(buf[:n]); werr != nil {
						return
					}
				}
				if rerr != nil {
					if !a.terminal {
						stdinW.clientDisconnected()
					}
					return
				}
			}
		}()
	}

	// Seal every inherited fd close-on-exec before any child is
	// spawned from this process. The watcher inherits the stdio
	// FIFO ends and attach listener via ExtraFiles (CLOEXEC
	// cleared); without sealing, each `runsc state`/`wait` CLI
	// child spawned by waitForContainerExit inherits a copy of
	// the stdin FIFO write end. The long-lived `runsc wait`
	// child then holds a writer for the container's whole life,
	// so guest stdin EOF never arrives even after the watcher
	// closes its own copy (verified: attached `cat` printed its
	// input then hung; sentry thread blocked in host read(253)
	// with writers still counted by the fifo translator).
	// CLOEXEC does not affect in-process use by the shuttles,
	// attach loop, or this goroutine.
	sealAllFDs()

	code, werr := waitForContainerExit(a, startAccept)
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
	// Guest stdin EOF for any lingering reader, then FIFO cleanup
	// (see doCreate for why the parent must not remove them).
	stdinW.closeEOF()
	if a.terminal {
		_ = os.Remove(filepath.Join(a.bundle, "ctl"))
		_ = os.Remove(ctlSocketPath(a.bundle))
	}
	_ = os.Remove(filepath.Join(a.bundle, "stdio.stdout.fifo"))
	_ = os.Remove(filepath.Join(a.bundle, "stdio.stderr.fifo"))
	_ = os.Remove(filepath.Join(a.bundle, "stdio.stdin.fifo"))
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

	// Terminal execs are served the same way as create: the
	// child listens on the console socket and shuttles the PTY
	// master to the attach client. See doCreate and
	// serveConsoleSocket. The -t reject that lived here (boot75)
	// is gone now that runsc allocates BSD pty pairs (zz19).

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
	// Mirror the watcher: point stderr at this session's
	// watcher.log so goroutine dumps survive (libpod's exec
	// stderr pipe discards them after the parent exits).
	watcherLogInit(a.bundle)
	redirectStderrToWatcherLog()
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
	runtimeArgs = append(runtimeArgs, "exec", "--process", a.execProcessSpec)
	if a.terminal {
		// --console-socket must precede the container ID: Go's
		// flag parsing stops at the first positional, so a
		// trailing flag becomes an extra argument and runsc
		// exec rejects it ("only the container-id is required",
		// boot91: usage error in the exec watcher.log, never
		// dials the console socket).
		runtimeArgs = append(runtimeArgs, "--console-socket", execConsoleSocketPathFor(a.containerUUID))
	}
	runtimeArgs = append(runtimeArgs, a.containerID)

	// Accept libpod's attach connection (libpod dials before
	// writing the start nonce; the connection waits in the
	// kernel backlog until here). Detached exec never dials:
	// libpod's ExecContainerDetached only reads the attach pipe
	// and writes the start nonce, so an unbounded Accept parks
	// forever and the guest command never runs (verified:
	// exec -d hangs, no runsc exec, marker never written).
	// Bound the wait: on timeout, self-connect as the client so
	// the session proceeds with output discarded (detached
	// semantics; attached clients connect within milliseconds).
	detachedExec := false
	watcherLogInit(a.bundle)
	watcherLogf("exec child start pid=%d bundle=%s", os.Getpid(), a.bundle)
	if ul, ok := ln.(*net.UnixListener); ok {
		_ = ul.SetDeadline(time.Now().Add(execAcceptTimeout))
	}
	// Start the ctl listener BEFORE Accept for terminal sessions:
	// libpod's HTTP exec attach resizes before dialing this attach
	// socket, and that dial rendezvous deadlocks against Accept
	// (see winsizeTarget). Sizes queue on winsizeTgt until
	// runExecTerminal supplies the PTY master. The socket lives at
	// a short hashed path behind a <bundle>/ctl symlink (bundle
	// paths exceed Hurd's sun_path), mirroring doCreate.
	var winsizeTgt *winsizeTarget
	if a.terminal {
		winsizeTgt = &winsizeTarget{}
		ctlPath := ctlSocketPath(a.bundle)
		ctlLink := filepath.Join(a.bundle, "ctl")
		_ = os.Remove(ctlLink)
		if lerr := os.Symlink(ctlPath, ctlLink); lerr == nil {
			defer func() {
				_ = os.Remove(ctlLink)
				_ = os.Remove(ctlPath)
			}()
			go ctlListener(ctlPath, winsizeTgt, watcherLogf)
		} else {
			watcherLogf("exec ctl symlink %s -> %s: %v", ctlLink, ctlPath, lerr)
		}
	}
	conn, err := ln.Accept()
	watcherLogf("exec accept err=%v", err)
	if err != nil {
		if isTimeout(err) {
			watcherLogf("exec accept timeout, self-dialing %s", attachSockPath)
			selfConn, derr := net.Dial("unixpacket", attachSockPath)
			watcherLogf("exec self-dial err=%v", derr)
			if derr != nil {
				writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("detached self-dial attach: %v", derr)})
				return fmt.Errorf("detached self-dial attach: %w", derr)
			}
			// Serve the self-dialed connection: the dial queued a peer in
			// the backlog, so accept it as the session conn and discard
			// framed output in a goroutine. The dialed end stays open as
			// the discard sink; closing the listener is unnecessary.
			_ = ln.(*net.UnixListener).SetDeadline(time.Time{})
			srvConn, aerr := ln.Accept()
			watcherLogf("exec second accept err=%v", aerr)
			if aerr != nil {
				writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("detached second accept: %v", aerr)})
				return fmt.Errorf("detached second accept: %w", aerr)
			}
			go func() {
				_, _ = io.Copy(io.Discard, selfConn)
			}()
			conn = srvConn
			detachedExec = true
		} else {
			writeSync(syncPipe, syncInfo{Data: -1, Message: fmt.Sprintf("accept attach: %v", err)})
			return fmt.Errorf("accept attach: %w", err)
		}
	}
	defer conn.Close()
	watcherLogf("exec session conn ready detached=%v", detachedExec)

	if a.terminal {
		return runExecTerminal(a, runtimeArgs, conn, syncPipe, winsizeTgt, detachedExec)
	}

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

// runExecTerminal serves a `podman exec -t` session: listen on
// the console socket, spawn `runsc exec --console-socket`, receive
// the PTY master, then shuttle it bidirectionally to the framed
// attach conn. Mirrors the manual boot90 verification where the
// guest reported /dev/pts/0 and echoed input through the master.
// Detached terminal execs have no client reading the master;
// discarding still works (the guest just sees a reader).
func runExecTerminal(a *createArgs, runtimeArgs []string, conn net.Conn, syncPipe *os.File, winsizeTgt *winsizeTarget, detachedExec bool) error {
	consolePath := execConsoleSocketPathFor(a.containerUUID)
	ln, err := listenConsoleSocket(consolePath)
	if err != nil {
		writeSync(syncPipe, syncInfo{Data: -1, Message: err.Error()})
		return err
	}
	defer ln.Close()
	defer os.Remove(consolePath)

	// Spawn through /bin/sh like the non-terminal exec path and
	// doCreate: a direct Go forkExec from this multithreaded
	// child (Accept goroutine blocked) wedges the Hurd fork
	// helper pthread (same deadlock class as the watcher's
	// state polls; verified: no runsc exec process, no master,
	// child parked in Start forever).
	quotedArgs := make([]string, 0, len(runtimeArgs)+1)
	quotedArgs = append(quotedArgs, fmt.Sprintf("%q", a.runtime))
	for _, arg := range runtimeArgs {
		quotedArgs = append(quotedArgs, fmt.Sprintf("%q", arg))
	}
	cmd := exec.Command("/bin/sh", "-c", "exec "+strings.Join(quotedArgs, " "))
	cmd.Env = os.Environ()
	// Detach stdio: runsc exec's child would otherwise inherit
	// libpod's stderr capture pipe write-end, and the guest
	// process lives inside the sandbox for the session (same
	// awaitGoroutines class as creates; boot91). Diagnostics go
	// to this session's watcher.log instead of /dev/null so a
	// spawn failure is visible where the watcher logs already
	// are.
	if lf, lerr := os.OpenFile(watcherLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); lerr == nil {
		defer lf.Close()
		if dn, derr := os.OpenFile(os.DevNull, os.O_RDWR, 0); derr == nil {
			defer dn.Close()
			cmd.Stdin = dn
			cmd.Stdout = dn
		}
		cmd.Stderr = lf
	} else if dn, derr := os.OpenFile(os.DevNull, os.O_RDWR, 0); derr == nil {
		defer dn.Close()
		cmd.Stdin = dn
		cmd.Stdout = dn
		cmd.Stderr = dn
	}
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

	master, err := recvConsoleMaster(ln)
	if err != nil {
		_ = cmd.Process.Kill()
		watcherLogf("exec terminal console: %v", err)
		return err
	}
	defer master.Close()
	watcherLogf("exec terminal master fd=%d detached=%v", master.Fd(), detachedExec)
	// The ctl listener was started by runExecChild before Accept
	// (see winsizeTarget); hand it the master now, applying any
	// size libpod sent before the PTY existed.
	winsizeTgt.setMaster(master, watcherLogf)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		frameCopy(master, conn, attachPipeStdout)
	}()
	go func() {
		buf := make([]byte, 8192)
		for {
			n, rerr := conn.Read(buf)
			if n > 0 {
				payload := buf[:n]
				if payload[0] == attachPipeStdin {
					payload = payload[1:]
				}
				if len(payload) > 0 {
					if _, werr := master.Write(payload); werr != nil {
						return
					}
				}
			}
			if rerr != nil {
				return
			}
		}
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

// attachReplayMaxFrames bounds the late-joiner replay buffer (see
// attachConnSet). Fast containers can emit all output before libpod's
// attach client connects (accept is deferred to watcher phase 2), and
// without replay that output is lost to the client even though it
// reached ctr.log (boot55: fanout nconns=0, accept 1s later). The
// limits only need to cover output produced before the first client
// connects; buffer retention stops once a client has connected, so a
// long-lived container does not grow this without bound. A fast guest
// can emit thousands of small reads during that deferred-accept
// window (boot85: about 40 KiB across roughly 2300 tiny frames,
// which exhausted the former 256-frame cap while staying far below
// the byte cap), so the frame allowance must not be the binding
// constraint for ordinary line output. Drop-oldest beyond either cap
// still degrades to lossy behavior rather than wedging the watcher.
const (
	attachReplayMaxFrames = 65536
	attachReplayMaxBytes  = 1 << 20
)

type attachConnSet struct {
	mu           sync.Mutex
	conns        map[net.Conn]struct{}
	replay       [][]byte
	replayBytes  int
	replayClosed bool
}

func (s *attachConnSet) add(c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil {
		s.conns = make(map[net.Conn]struct{})
	}
	s.conns[c] = struct{}{}
	// Replay frames produced before this client connected (see
	// attachReplayMaxFrames). Holding mu across the replay keeps
	// frame order: live Writes block until replay finishes, and
	// the new conn sees buffered frames strictly before later ones.
	if s.replayClosed {
		return
	}
	for _, frame := range s.replay {
		if _, err := c.Write(frame); err != nil {
			watcherLog("attach replay prune conn=%p err=%v", c, err)
			_ = c.Close()
			delete(s.conns, c)
			return
		}
	}
	if len(s.replay) > 0 {
		watcherLog("attach replay conn=%p frames=%d", c, len(s.replay))
	}
}

// Registered conns are deliberately NOT unregistered when the
// client's stdin half-closes (CloseWrite on stdin EOF): that
// would kill the write side, and output produced after stdin
// EOF would never reach the client (`podman attach` with
// stdin=/dev/null then hangs forever receiving nothing,
// verified). Conns leave the set only on write failure (pruned
// in Write) or at container exit (closeAll).

// closeAll closes every tracked connection. Called by the watcher
// at container exit so clients observe EOF on their read side.
func (s *attachConnSet) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replayClosed = true
	s.replay = nil
	s.replayBytes = 0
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
	watcherLog("attach fanout nconns=%d bytes=%d", len(s.conns), len(data))
	// Buffer for late joiners (see attachReplayMaxFrames). Copy the
	// frame: the shuttle reuses its buffer across reads. Append
	// even when conns is empty and after closeAll bookkeeping has
	// run only if not closed; closed sets drop silently.
	if !s.replayClosed {
		frame := append([]byte(nil), data...)
		s.replay = append(s.replay, frame)
		s.replayBytes += len(frame)
		for len(s.replay) > attachReplayMaxFrames || s.replayBytes > attachReplayMaxBytes {
			s.replayBytes -= len(s.replay[0])
			s.replay = s.replay[1:]
		}
	}
	for c := range s.conns {
		if _, err := c.Write(data); err != nil {
			watcherLog("attach fanout prune conn=%p err=%v", c, err)
			_ = c.Close()
			delete(s.conns, c)
		}
	}
	return len(data), nil
}

var errStdinClosed = errors.New("attach stdin writer closed")

// attachStdinWriter owns the guest stdin FIFO write end on behalf
// of acceptAttachLoop. It tracks how many attach clients are
// currently connected: while at least one client is connected the
// write end stays open and payloads flow to the guest. When the
// last client disconnects (its drain goroutine sees EOF, which on
// Hurd means the client half-closed its stdin), the write end is
// CLOSED, delivering EOF to the guest reader — matching C conmon,
// where the container's stdin EOFs when the attach client goes
// away. Without this, `podman run -i ... cat` prints its input then
// hangs forever in read (verified), and `sh read` never returns.
// The next client to connect reopens the FIFO by path: the open
// rendezvouses with the guest's existing read end (the sentry holds
// it for the container's life), so new input flows again. A failed
// reopen (fifo hang/EOF race) drops input for that generation
// rather than wedging the watcher; the error is logged.
// The zero value is not usable; construct via newAttachStdinWriter.
type attachStdinWriter struct {
	mu        sync.Mutex
	path      string
	w         *os.File // nil while no client connected (EOF delivered)
	connected int      // live attach clients feeding stdin
	closed    bool     // set by closeEOF: parked writers must stop
}

func newAttachStdinWriter(path string, initial *os.File) *attachStdinWriter {
	// The inherited write end (ExtraFiles fd 6) was opened blocking
	// by the parent for the FIFO rendezvous. Switch it to
	// O_NONBLOCK so write() can poll a full FIFO without holding
	// locks or freezing the drain goroutine (boot87 stdin flood
	// wedge: 64KiB FIFO full before the guest started reading
	// parked the watcher forever). Guest readers are unaffected:
	// O_NONBLOCK is per-open-file-description on the writer side.
	if initial != nil {
		flags, err := syscall.Fcntl(int(initial.Fd()), syscall.F_GETFL, 0)
		if err == nil && flags&syscall.O_NONBLOCK == 0 {
			_, _ = syscall.Fcntl(int(initial.Fd()), syscall.F_SETFL, flags|syscall.O_NONBLOCK)
		}
	}
	return &attachStdinWriter{path: path, w: initial}
}

// clientConnected records a new attach client. If the write end was
// closed at the previous generation's EOF, reopen it by path.
func (s *attachStdinWriter) clientConnected() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connected++
	if s.w == nil && s.path != "" {
		f, err := os.OpenFile(s.path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			watcherLog("attach stdin reopen %s: %v (input dropped for this client)", s.path, err)
			return
		}
		// Keep the reopened writer out of runtime CLI children
		// spawned later from this process (see sealAllFDs call
		// site in runWatcher): a leaked copy would keep the
		// FIFO writer count nonzero and suppress guest EOF.
		sealInheritedFD(f)
		s.w = f
		watcherLog("attach stdin reopened %s", s.path)
	}
}

// clientDisconnected records a client EOF. On the last client the
// write end is closed so the guest reader observes EOF. Terminal
// mode (path == "") never closes here: a PTY has no EOF, and the
// master must survive client half-close until container exit.
func (s *attachStdinWriter) clientDisconnected() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.connected > 0 {
		s.connected--
	}
	if s.connected == 0 && s.w != nil && s.path != "" {
		_ = s.w.Close()
		s.w = nil
		watcherLog("attach stdin EOF delivered (write end closed)")
	}
}

// closeStrayStdinFDs closes every open fd in this process besides
// keepFd that references the same inode as path (the guest stdin
// FIFO). Hurd's fifo translator reports EOF only when the writer
// count reaches zero; a single stray dup (observed: watcher fd 15
// duplicating the inherited ExtraFiles writer) suppresses EOF for
// the container's whole life. Matching is by (dev, ino) from
// Fstat/Stat so unrelated files are never touched. Best-effort:
// stat failures skip the fd.
func closeStrayStdinFDs(path string, keepFd int) {
	var want syscall.Stat_t
	if err := syscall.Stat(path, &want); err != nil {
		watcherLog("stdin dedup: stat %s: %v (skipped)", path, err)
		return
	}
	for fd := 3; fd < 256; fd++ {
		if fd == keepFd {
			continue
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			continue
		}
		if st.Ino == want.Ino && st.Fsid == want.Fsid {
			// Fsid is the Hurd fsid/dev-ish field present on
			// this Stat_t layout; Ino alone on the same
			// mount is already conclusive for bundle FIFOs,
			// and Fsid equality guards cross-device reuse.
			_ = syscall.Close(fd)
			watcherLog("stdin dedup: closed stray fd %d (dev/fs ino %d)", fd, st.Ino)
		}
	}
}

// write forwards one payload to the guest stdin FIFO. The FIFO
// write end is opened O_NONBLOCK (see newAttachStdinWriter), so a
// full Hurd FIFO (64KiB) must not park the drain goroutine here:
// that would freeze the whole attach socket pair, including
// output fanout under its lock. Instead, park only this writer
// (no locks held) with a short poll until the guest drains or
// the write end is closed by clientDisconnected/closeEOF, which
// is detected through the closed flag (a parked Write on a
// closed fd does not reliably wake on Hurd).
func (s *attachStdinWriter) write(payload []byte) (int, error) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return 0, errStdinClosed
		}
		w := s.w
		s.mu.Unlock()
		if w == nil {
			return 0, nil
		}
		n, err := w.Write(payload)
		if n > 0 {
			return n, err
		}
		if err == nil {
			return 0, nil
		}
		if errors.Is(err, syscall.EAGAIN) {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		return n, err
	}
}

// closeEOF delivers final EOF at watcher exit (idempotent helper
// for the inherited initial handle; see runWatcher).
func (s *attachStdinWriter) closeEOF() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.w != nil {
		_ = s.w.Close()
		s.w = nil
	}
}

// acceptAttachLoop accepts attach clients and dedicates one goroutine
// per conn to its stdin direction: framed packets (type byte
// AttachPipeStdin + payload) are unwrapped and written to the guest
// stdin FIFO. stdinW may be nil (manual watcher invocation without
// inheritance), in which case input is drained and dropped as before.
// Multiple conns write under a mutex so frames from different clients
// never interleave mid-packet in the FIFO.
func acceptAttachLoop(ln net.Listener, set *attachConnSet, stdinW *attachStdinWriter) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		set.add(conn)
		watcherLog("attach accept conn=%p", conn)
		if stdinW != nil {
			stdinW.clientConnected()
		}
		go func(c net.Conn) {
			// NOTE: deliberately no set.remove(c) on exit. The
			// drain goroutine ends when the client half-closes
			// its stdin (CloseWrite), which for `podman attach`
			// with stdin at EOF happens immediately; removing
			// the conn from the broadcast set then would drop
			// every later output frame and orphan the write
			// side (closeAll only closes registered conns).
			// The conn stays registered for writing until a
			// write fails (pruned in Write) or the container
			// exits (closeAll). Guest-stdin EOF is delivered
			// via stdinW.clientDisconnected when the last
			// client goes away (see attachStdinWriter).
			defer func() {
				if stdinW != nil {
					stdinW.clientDisconnected()
				}
			}()
			buf := make([]byte, 8192)
			for {
				n, rerr := c.Read(buf)
				if n > 0 {
					watcherLog("attach stdin read conn=%p n=%d first=%q stdinW=%v", c, n, buf[:min(n, 16)], stdinW != nil)
				}
				if n > 0 && stdinW != nil {
					payload := buf[:n]
					if payload[0] == attachPipeStdin {
						payload = payload[1:]
					}
					if len(payload) > 0 && stdinW != nil {
						// A single socket read can carry several
						// framed stdin messages concatenated? No:
						// libpod writes one frame per Write, and
						// seqpacket preserves boundaries, so one
						// Read is one frame. But write() may accept
						// only part of a nonblocking FIFO write;
						// loop over the remainder so no payload
						// bytes are dropped at the 64KiB bound.
						for len(payload) > 0 {
							nw, werr := stdinW.write(payload)
							watcherLog("attach stdin write conn=%p nw=%d werr=%v", c, nw, werr)
							if werr != nil || nw == 0 {
								break
							}
							payload = payload[nw:]
						}
					}
				}
				if rerr != nil {
					watcherLog("attach drain end conn=%p err=%v", c, rerr)
					return
				}
			}
		}(conn)
	}
}
