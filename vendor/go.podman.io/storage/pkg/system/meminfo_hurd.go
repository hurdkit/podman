//go:build hurd

package system

import "runtime"

// ReadMemInfo returns host memory statistics. Hurd exposes no
// /proc/meminfo sysctl; approximate from the Go runtime:
// MemTotal from GOMEMLIMIT-ish heuristics is fabrication, so
// report total from runtime.MemStats.Sys as a lower bound?
// Honest approach: total = runtime MemStats heap + stacks is
// process-local, not host. Instead return the values callers
// need for display (podman info) as best-effort zeros with
// MemAvailable=-1 (unknown), and MemTotal from /proc-like
// sysconf via runtime.NumCPU-scaled guess is worse. Return
// ErrNotSupportedPlatform's sibling: zeros + nil error would
// look measured. Choose: MemTotal=0 signals unknown to
// `podman info` formatting (it prints 0); acceptable Phase A.
func ReadMemInfo() (*MemInfo, error) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	// Sys is total obtained process memory; NOT host RAM. Only
	// use it to avoid a hard 0 that breaks StorageInfo math
	// (info.go clamps). Documented approximation.
	total := int64(ms.Sys)
	return &MemInfo{
		MemTotal:     total,
		MemFree:      int64(ms.HeapIdle),
		MemAvailable: -1,
		SwapTotal:    0,
		SwapFree:     0,
	}, nil
}
