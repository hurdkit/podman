//go:build hurd

package ignition

// Hurd has no equivalent of the Linux timezone symlink lookup used
// for Ignition; return empty so callers skip the timezone link,
// matching the freebsd/windows stubs.
func getLocalTimeZone() (string, error) {
	return "", nil
}
