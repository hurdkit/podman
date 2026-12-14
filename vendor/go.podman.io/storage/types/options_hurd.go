//go:build hurd

package types

// Hurd uses the Linux FHS paths for container storage defaults.
const (
	defaultRunRoot   string = "/run/containers/storage"
	defaultGraphRoot string = "/var/lib/containers/storage"
)
