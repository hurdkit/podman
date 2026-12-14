//go:build !remote

package libpod

import (
	"errors"
	"math"

	"go.podman.io/podman/v6/libpod/define"
)

// Hurd has no cgroupfs or /proc accounting to read container
// stats from. Report unsupported rather than fabricating zeros
// that look like measured values (see stuff/hurd_plan.md §5 Phase D).
func (c *Container) getPlatformContainerStats(_ *define.ContainerStats, _ *define.ContainerStats) error {
	return errors.New("container stats are not supported on hurd")
}

func (c *Container) getMemLimit() uint64 {
	resources := c.LinuxResources()
	if resources != nil && resources.Memory != nil && resources.Memory.Limit != nil {
		return uint64(*resources.Memory.Limit)
	}
	return uint64(math.MaxUint64)
}

func calculateCPUPercent(currentCPU, previousCPU, now, previousSystem uint64) float64 {
	var (
		cpuPercent  = 0.0
		cpuDelta    = float64(currentCPU - previousCPU)
		systemDelta = float64(now - previousSystem)
	)
	if systemDelta > 0.0 && cpuDelta > 0.0 {
		cpuPercent = (cpuDelta / systemDelta) * 100
	}
	return cpuPercent
}

func getOnlineCPUs(_ *Container) (int, error) {
	return -1, errors.New("getOnlineCPUs is not supported on hurd")
}
