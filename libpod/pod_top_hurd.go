//go:build !remote

package libpod

import "errors"

// GetPodPidInformation is unsupported on Hurd for the same reason
// as Container.Top: see container_top_hurd.go.
func (p *Pod) GetPodPidInformation(_ []string) ([]string, error) {
	return nil, errors.New("podman top is not supported on hurd")
}
