//go:build darwin || windows || freebsd || hurd

package util

import "errors"

// FindDeviceNodes is not implemented anywhere except Linux.
func FindDeviceNodes(_ bool) (map[string]string, error) {
	return nil, errors.New("not supported on non-Linux OSes")
}
