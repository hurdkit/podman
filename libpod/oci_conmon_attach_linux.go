//go:build !remote

package libpod

import (
	"fmt"
	"net"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// attachSocketPath is the on-disk attach socket for a container.
// Linux sun_path is 108 bytes; bundle paths fit after the symlink
// trick in openUnixSocket, so keep the historical location.
func attachSocketPath(bundlePath, _ string) string {
	return filepath.Join(bundlePath, "attach")
}

// execAttachSocketPath is the on-disk attach socket for an exec session.
func execAttachSocketPath(bundlePath, _ string) string {
	return filepath.Join(bundlePath, "attach")
}

func openUnixSocket(path string) (*net.UnixConn, error) {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	return net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: fmt.Sprintf("/proc/self/fd/%d", fd), Net: "unixpacket"})
}
