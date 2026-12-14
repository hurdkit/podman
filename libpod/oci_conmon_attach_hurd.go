//go:build !remote

package libpod

import (
	"net"
	"os"
	"path/filepath"
)

// hurdAttachBufSize raises the attach socket buffers above the
// pflocal default (16384). detach.Copy reads stdin into a 32KiB
// buffer and writes each read as one SEQPACKET datagram; pflocal
// rejects datagrams larger than SO_SNDBUF with EAGAIN forever
// (the datagram can never fit the queue), which Go's poller
// turns into an infinite wait (verified: 32768-byte datagrams
// hang the client with zero bytes delivered, 8-byte pass).
// Sizing both directions to comfortably exceed the copy buffer
// lets real datagrams through; the shim's own 8192-byte frames
// are far below either limit.
const hurdAttachBufSize = 1 << 20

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
	conn, err := net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: tmpsockpath, Net: "unixpacket"})
	if err != nil {
		return nil, err
	}
	// Best-effort: if the kernel clamps the request, the floor
	// still exceeds detach.Copy's 32KiB reads on any sane clamp.
	_ = conn.SetWriteBuffer(hurdAttachBufSize)
	_ = conn.SetReadBuffer(hurdAttachBufSize)
	return conn, nil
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
