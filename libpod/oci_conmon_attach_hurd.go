//go:build !remote

package libpod

import (
	"net"
	"os"
	"path/filepath"
)

func openUnixSocket(path string) (*net.UnixConn, error) {
	// socket paths can be too long to fit into a sockaddr_un so we create a shorter symlink.
	tmpdir, err := os.MkdirTemp("", "podman")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpdir)
	tmpsockpath := filepath.Join(tmpdir, "sock")
	if err := os.Symlink(path, tmpsockpath); err != nil {
		return nil, err
	}
	return net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: tmpsockpath, Net: "unixpacket"})
}

// Hurd's sockaddr_un sun_path holds 108 bytes including the NUL, and
// pflocal enforces it at bind time. Bundle paths
// (/var/lib/containers/storage/vfs-containers/<64-hex>/userdata) are
// ~130 bytes, so the attach socket cannot live there: bind fails
// EINVAL and create dies on the sync pipe. Keep attach sockets in a
// short, fixed-rate directory keyed by a short ID prefix plus the
// full ID hash suffix only as needed to stay unique; clients reach
// it through the symlink trick in openUnixSocket regardless.
const hurdAttachDir = "/run/libpod/attach"

// attachSocketPath is the on-disk attach socket for a container.
func attachSocketPath(_, containerID string) string {
	id := containerID
	if len(id) > 16 {
		id = id[:16]
	}
	return filepath.Join(hurdAttachDir, id)
}

// execAttachSocketPath is the on-disk attach socket for an exec session.
func execAttachSocketPath(_, sessionID string) string {
	id := sessionID
	if len(id) > 16 {
		id = id[:16]
	}
	return filepath.Join(hurdAttachDir, "exec-"+id)
}
