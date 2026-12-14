//go:build hurd

package signal

import (
	"syscall"
)

// SignalMap is a map of Hurd signals. Values come from the
// syscall package constants, never raw numbers: Hurd numbering
// differs from Linux (e.g. SIGCHLD is 20 and SIGURG is 16), and
// the Linux map in signal_unsupported.go otherwise collides
// with Go runtime signals (async preemption SIGURG) and child
// notifications (SIGCHLD), which the attach sig-proxy then
// forwards to the container as spurious TSTP/STKFLT stops.
// Hurd has no real-time signals in the Go syscall table, so
// RTMIN/RTMAX entries are omitted.
var SignalMap = map[string]syscall.Signal{
	"ABRT":   syscall.SIGABRT,
	"ALRM":   syscall.SIGALRM,
	"BUS":    syscall.SIGBUS,
	"CHLD":   syscall.SIGCHLD,
	"CLD":    syscall.SIGCHLD,
	"CONT":   syscall.SIGCONT,
	"EMT":    syscall.SIGEMT,
	"FPE":    syscall.SIGFPE,
	"HUP":    syscall.SIGHUP,
	"ILL":    syscall.SIGILL,
	"INFO":   syscall.SIGINFO,
	"INT":    syscall.SIGINT,
	"IO":     syscall.SIGIO,
	"IOT":    syscall.SIGABRT,
	"KILL":   syscall.SIGKILL,
	"LOST":   syscall.SIGLOST,
	"PIPE":   syscall.SIGPIPE,
	"POLL":   syscall.SIGIO,
	"PROF":   syscall.SIGPROF,
	"QUIT":   syscall.SIGQUIT,
	"SEGV":   syscall.SIGSEGV,
	"STOP":   syscall.SIGSTOP,
	"SYS":    syscall.SIGSYS,
	"TERM":   syscall.SIGTERM,
	"TRAP":   syscall.SIGTRAP,
	"TSTP":   syscall.SIGTSTP,
	"TTIN":   syscall.SIGTTIN,
	"TTOU":   syscall.SIGTTOU,
	"URG":    syscall.SIGURG,
	"USR1":   syscall.SIGUSR1,
	"USR2":   syscall.SIGUSR2,
	"VTALRM": syscall.SIGVTALRM,
	"WINCH":  syscall.SIGWINCH,
	"XCPU":   syscall.SIGXCPU,
	"XFSZ":   syscall.SIGXFSZ,
}

const (
	sigrtmin = 34
	sigrtmax = 64

	SIGWINCH = syscall.SIGWINCH
)

// isSignalIgnoredBySigProxy determines whether sig-proxy should ignore syscall signal
func isSignalIgnoredBySigProxy(s syscall.Signal) bool {
	// Same rationale as signal_linux.go: SIGCHLD/SIGPIPE are
	// for podman itself, SIGURG is Go runtime preemption,
	// SIGSTOP cannot be caught.
	switch s {
	case syscall.SIGCHLD, syscall.SIGPIPE, syscall.SIGURG, syscall.SIGSTOP:
		return true
	default:
		return false
	}
}
