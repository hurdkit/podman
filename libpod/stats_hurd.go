//go:build !remote

package libpod

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	goruntime "runtime"
	"time"

	"go.podman.io/podman/v6/libpod/define"
)

// runscEventsStats mirrors the JSON emitted by `runsc events -stats`
// (sentryapi.Stats in gVisor). Only the fields libpod reports are
// decoded; the rest is ignored.
type runscEventsStats struct {
	Data struct {
		CPU struct {
			Usage struct {
				Total uint64 `json:"total"`
			} `json:"usage"`
		} `json:"cpu"`
		Memory struct {
			Usage struct {
				Usage uint64 `json:"usage"`
			} `json:"usage"`
		} `json:"memory"`
		Pids struct {
			Current uint64 `json:"current"`
		} `json:"pids"`
	} `json:"data"`
}

// getPlatformContainerStats reports container stats from the OCI
// runtime's own accounting (`runsc events -stats`, backed by the
// sentry's per-thread-group CPU accounting and sandbox memory
// accounting). Hurd has no cgroupfs to read, and there is no host
// /proc accounting for guest tasks (they are sentry threads, not
// host processes), so the runtime is the only honest source.
// Verified in-guest: a spinning guest reports ~1s CPU per second
// of wall time; a sleeping guest reports its small idle total.
func (c *Container) getPlatformContainerStats(stats *define.ContainerStats, previousStats *define.ContainerStats) error {
	runtimePath := c.ociRuntime.Path()
	if runtimePath == "" {
		return errors.New("cannot determine OCI runtime path for stats")
	}
	// `events` is a global-flag subcommand like create: runtime args
	// (log/root/platform selections made by libpod) must precede the
	// verb or runsc rejects them. Reuse the conmon runtime's flag set
	// when available so the events client finds the same sandbox
	// root/state the create client wrote.
	args := []string{}
	if cr, ok := c.ociRuntime.(*ConmonOCIRuntime); ok {
		args = append(args, cr.runtimeFlags...)
	}
	args = append(args, "events", "-stats", c.ID())
	out, err := exec.CommandContext(context.Background(), runtimePath, args...).Output()
	if err != nil {
		return fmt.Errorf("running %s events for container %s stats: %w", runtimePath, c.ID(), err)
	}
	var ev runscEventsStats
	if err := json.Unmarshal(out, &ev); err != nil {
		return fmt.Errorf("decoding runtime events for container %s: %w", c.ID(), err)
	}

	// A restarted container (new sandbox) reports a smaller total
	// than the previous sample; mirror the Linux twin's reset.
	if previousStats.CPUNano > ev.Data.CPU.Usage.Total {
		previousStats = &define.ContainerStats{
			SystemNano: uint64(c.state.StartedTime.UnixNano()),
		}
	}

	now := uint64(time.Now().UnixNano())
	stats.CPUNano = ev.Data.CPU.Usage.Total
	stats.Duration = ev.Data.CPU.Usage.Total
	stats.UpTime = time.Duration(stats.Duration)
	stats.CPU = calculateCPUPercent(stats.CPUNano, previousStats.CPUNano, now, previousStats.SystemNano)
	stats.AvgCPU = calculateCPUPercent(stats.CPUNano, 0, now, uint64(c.state.StartedTime.UnixNano()))
	stats.MemUsage = ev.Data.Memory.Usage.Usage
	stats.MemLimit = c.getMemLimit()
	if stats.MemLimit > 0 {
		stats.MemPerc = (float64(stats.MemUsage) / float64(stats.MemLimit)) * 100
	}
	stats.PIDs = ev.Data.Pids.Current
	stats.SystemNano = now
	return nil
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

func getOnlineCPUs(c *Container) (int, error) {
	if c.state.State != define.ContainerStateRunning {
		return -1, fmt.Errorf("container %s is not running: %w", c.ID(), define.ErrCtrStopped)
	}
	// Hurd has no sysctl hw.ncpu; the Go runtime knows the host
	// CPU count (NumCPU reports at least 1).
	return goruntime.NumCPU(), nil
}
