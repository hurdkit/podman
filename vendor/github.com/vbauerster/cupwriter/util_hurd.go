//go:build hurd

package cupwriter

import "golang.org/x/sys/unix"

// Hurd uses TIOCGETA (BSD-style) rather than Linux TCGETS; the
// numeric values match via the x/sys/unix Hurd shim.
const ioctlReadTermios = unix.TIOCGETA
