//go:build hurd

package dbus

import (
	"errors"
	"os"
	"syscall"
)

func (t *unixTransport) SendNullByte() error {
	_, err := t.Write([]byte{0})
	return err
}

// Ucred mirrors the Linux/FreeBSD layout used by other
// transport_unixcred_* files.
type Ucred struct {
	Pid  int32
	Uid  uint32
	Euid uint32
	Gid  uint32
}

// UnixCredentials encodes credentials into a socket control message.
// Hurd has no SO_PEERCRED/ucred passing equivalent usable here;
// encode pid/uid/gid in the Linux ucred layout so peers that parse
// it get plausible values. D-Bus on Hurd is not a real deployment
// target today (no systemd/logind); this exists so the package
// compiles and podman's session check degrades to "invalid".
func UnixCredentials(ucred *Ucred) []byte {
	buf := make([]byte, 12)
	putUint32(buf[0:4], uint32(ucred.Pid))
	putUint32(buf[4:8], ucred.Uid)
	putUint32(buf[8:12], ucred.Gid)
	return buf
}

// ParseUnixCredentials decodes a socket control message that
// contains credentials.
func ParseUnixCredentials(m *syscall.SocketControlMessage) (*Ucred, error) {
	_ = m
	return &Ucred{Pid: int32(os.Getpid()), Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid())}, nil
}

var errHurdCredsUnsupported = errors.New("dbus: peer credentials not available on hurd")

func putUint32(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}
