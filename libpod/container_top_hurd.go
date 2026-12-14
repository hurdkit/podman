//go:build !remote

package libpod

import (
	"errors"

	"github.com/sirupsen/logrus"
	"go.podman.io/podman/v6/pkg/util"
)

var isDescriptor = map[string]bool{}

func init() {
	allDescriptors, err := util.GetContainerPidInformationDescriptors()
	if err != nil {
		// Should never happen
		logrus.Debugf("failed call to util.GetContainerPidInformationDescriptors()")
		return
	}
	for _, d := range allDescriptors {
		isDescriptor[d] = true
	}
}

// Top is unsupported on Hurd: the FreeBSD implementation filters
// host ps(1) output by jail name (ps -J), a BSD extension Hurd ps
// does not have, and Hurd has no namespace to scope by. Returning
// an error beats exec'ing BSD flags that Hurd ps will reject.
func (c *Container) Top(_ []string) ([]string, error) {
	return nil, errors.New("podman top is not supported on hurd")
}
