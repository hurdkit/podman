//go:build hurd

package timezone

import "golang.org/x/sys/unix"

// Hurd has no O_PATH. Opening a directory O_RDONLY|O_NOFOLLOW is
// sufficient for the fd-relative securejoin operations here.
const openDirFlags = unix.O_RDONLY | unix.O_NOFOLLOW
