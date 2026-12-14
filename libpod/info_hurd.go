//go:build !remote

package libpod

import (
	"github.com/sirupsen/logrus"

	"go.podman.io/podman/v6/libpod/define"
)

func (r *Runtime) setPlatformHostInfo(_ *define.HostInfo) error {
	return nil
}

func timeToPercent(time uint64, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return 100.0 * float64(time) / float64(total)
}

// getCPUUtilization: Hurd has no /proc/stat or kern.cp_time
// sysctl. Return zeroed usage (not an error) so `podman info`
// renders with 0% instead of failing outright; the zeros are
// honest here because HostInfo.CPUUtilization is informational
// display data, not accounting. Logged at debug for operators.
func getCPUUtilization() (*define.CPUUsage, error) {
	logrus.Debug("CPU utilization not available on hurd, reporting zero")
	return &define.CPUUsage{}, nil
}
