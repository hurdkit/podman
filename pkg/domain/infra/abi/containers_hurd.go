//go:build !remote

package abi

// Hurd exposes open fds under /dev/fd like FreeBSD (no /proc).
const processFileDescriptorsPath = "/dev/fd"
