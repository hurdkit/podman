//go:build !remote

package libpod

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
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

// openControlFile returns a writer for terminal resize requests.
// Under C conmon on Linux, <bundle>/ctl is a FIFO opened
// O_WRONLY. On Hurd the shim serves resize requests on a
// unixpacket socket behind a <bundle>/ctl symlink instead:
// opening the socket node as a plain file fails EACCES
// (verified), while a SEQPACKET dial through a short temp
// symlink succeeds. Callers only Write and Close, so the dialed
// conn is dup'd into an *os.File via net.UnixConn.File.
func openControlFile(_ *Container, parentDir string) (*os.File, error) {
	return openControlFilePath(nil, filepath.Join(parentDir, "ctl"))
}

// openControlFilePath dials the ctl socket at an explicit path.
// The interactive CLI resize path (registerResizeFunc) writes
// through the same gate as the API resize path instead of
// open(2)ing the symlink directly, which fails EACCES on Hurd
// because the target is a socket node, not a plain file.
func openControlFilePath(_ *Container, controlPath string) (*os.File, error) {
	var lastErr error
	for range 600 {
		conn, err := openUnixSocket(controlPath)
		if err == nil {
			f, ferr := conn.File()
			_ = conn.Close()
			if ferr != nil {
				return nil, ferr
			}
			return f, nil
		}
		lastErr = err
		// ENOENT/ECONNREFUSED mean the watcher has not bound the
		// ctl socket yet (it starts after create returns); retry
		// briefly like the FIFO variant does for a missing reader.
		if !isRetryable(err) && !errors.Is(err, fs.ErrNotExist) {
			// openUnixSocket wraps dial errors; a not-yet-bound
			// socket surfaces as ENOENT or ECONNREFUSED inside.
			msg := err.Error()
			if !strings.Contains(msg, "no such file") && !strings.Contains(msg, "connection refused") {
				return nil, fmt.Errorf("could not open ctl file for terminal resize: %w", err)
			}
		}
		time.Sleep(time.Second / 10)
	}
	return nil, fmt.Errorf("timeout waiting for %q: %w", controlPath, lastErr)
}
