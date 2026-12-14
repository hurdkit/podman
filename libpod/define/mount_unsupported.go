//go:build !linux && !freebsd && !hurd

package define

const (
	// TypeBind is the type for mounting host dir
	TypeBind = "bind"
)
