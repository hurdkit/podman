//go:build hurd && !remote

package specgen

import (
	"fmt"

	spec "github.com/opencontainers/runtime-spec/specs-go"
	"go.podman.io/podman/v6/libpod/define"
)

func validatePlatformContainerSpec(s *SpecGenerator) error {
	if len(s.PortMappings) > 0 || (s.PublishExposedPorts != nil && *s.PublishExposedPorts) {
		return fmt.Errorf("publishing ports is not supported on Hurd (no port forwarding or network namespaces): %w", define.ErrInvalidArg)
	}
	if s.CgroupsMode != "" && s.CgroupsMode != "disabled" {
		return fmt.Errorf("cgroup mode %q is not supported on Hurd (Hurd has no cgroups; use --cgroups=disabled): %w", s.CgroupsMode, define.ErrInvalidArg)
	}
	if s.CgroupParent != "" {
		return fmt.Errorf("cgroup parent is not supported on Hurd (Hurd has no cgroups): %w", define.ErrInvalidArg)
	}
	if hasResourceLimits(s.ResourceLimits) {
		return fmt.Errorf("resource limits are not supported on Hurd (Hurd has no cgroups; the VM is the resource boundary): %w", define.ErrInvalidArg)
	}
	return nil
}

func validatePlatformPodSpec(p *PodSpecGenerator) error {
	if len(p.PortMappings) > 0 {
		return fmt.Errorf("publishing ports is not supported on Hurd (no port forwarding or network namespaces): %w", define.ErrInvalidArg)
	}
	if p.CgroupParent != "" {
		return fmt.Errorf("cgroup parent is not supported on Hurd (Hurd has no cgroups): %w", define.ErrInvalidArg)
	}
	if hasResourceLimits(p.ResourceLimits) {
		return fmt.Errorf("pod resource limits are not supported on Hurd (Hurd has no cgroups; the VM is the resource boundary): %w", define.ErrInvalidArg)
	}
	return nil
}

func hasResourceLimits(r *spec.LinuxResources) bool {
	if r == nil {
		return false
	}
	if len(r.Devices) > 0 || len(r.HugepageLimits) > 0 || len(r.Rdma) > 0 || len(r.Unified) > 0 {
		return true
	}
	if r.Pids != nil && r.Pids.Limit != nil {
		return true
	}
	if m := r.Memory; m != nil && (m.Limit != nil || m.Reservation != nil || m.Swap != nil ||
		m.Kernel != nil || m.KernelTCP != nil || m.Swappiness != nil ||
		m.DisableOOMKiller != nil || m.UseHierarchy != nil || m.CheckBeforeUpdate != nil) {
		return true
	}
	if c := r.CPU; c != nil && (c.Shares != nil || c.Quota != nil || c.Burst != nil ||
		c.Period != nil || c.RealtimeRuntime != nil || c.RealtimePeriod != nil ||
		c.Cpus != "" || c.Mems != "" || c.Idle != nil) {
		return true
	}
	if b := r.BlockIO; b != nil && (b.Weight != nil || b.LeafWeight != nil ||
		len(b.WeightDevice) > 0 || len(b.ThrottleReadBpsDevice) > 0 ||
		len(b.ThrottleWriteBpsDevice) > 0 || len(b.ThrottleReadIOPSDevice) > 0 ||
		len(b.ThrottleWriteIOPSDevice) > 0) {
		return true
	}
	if n := r.Network; n != nil && (n.ClassID != nil || len(n.Priorities) > 0) {
		return true
	}
	return false
}
