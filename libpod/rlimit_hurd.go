//go:build !remote && hurd

package libpod

// Hurd's syscall.Rlimit uses uint64 Cur/Max (like Linux), so the
// Linux rlimT width applies.
type rlimT uint64
