//go:build hurd && !remote

package specgen

import (
	"testing"

	spec "github.com/opencontainers/runtime-spec/specs-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.podman.io/common/libnetwork/types"
)

func TestHurdContainerValidateUnsupportedFeatures(t *testing.T) {
	publishAll := true
	zero := int64(0)
	memLimit := int64(1 << 20)
	tests := []struct {
		name    string
		s       *SpecGenerator
		wantErr string
	}{
		{
			name: "defaults accepted",
			s:    &SpecGenerator{ContainerCgroupConfig: ContainerCgroupConfig{CgroupsMode: "disabled"}},
		},
		{
			name: "port mappings rejected",
			s: &SpecGenerator{ContainerNetworkConfig: ContainerNetworkConfig{
				PortMappings: []types.PortMapping{{HostPort: 8080, ContainerPort: 80}},
			}},
			wantErr: "publishing ports is not supported on Hurd",
		},
		{
			name: "publish all rejected",
			s: &SpecGenerator{ContainerNetworkConfig: ContainerNetworkConfig{
				PublishExposedPorts: &publishAll,
			}},
			wantErr: "publishing ports is not supported on Hurd",
		},
		{
			name: "cgroup mode rejected",
			s: &SpecGenerator{ContainerCgroupConfig: ContainerCgroupConfig{
				CgroupsMode: "enabled",
			}},
			wantErr: "cgroup mode \"enabled\" is not supported on Hurd",
		},
		{
			name: "cgroup parent rejected",
			s: &SpecGenerator{ContainerCgroupConfig: ContainerCgroupConfig{
				CgroupsMode:  "disabled",
				CgroupParent: "/foo.slice",
			}},
			wantErr: "cgroup parent is not supported on Hurd",
		},
		{
			name: "memory limit rejected",
			s: &SpecGenerator{ContainerResourceConfig: ContainerResourceConfig{
				ResourceLimits: &spec.LinuxResources{Memory: &spec.LinuxMemory{Limit: &memLimit}},
			}},
			wantErr: "resource limits are not supported on Hurd",
		},
		{
			name: "pids limit rejected",
			s: &SpecGenerator{ContainerResourceConfig: ContainerResourceConfig{
				ResourceLimits: &spec.LinuxResources{Pids: &spec.LinuxPids{Limit: &zero}},
			}},
			wantErr: "resource limits are not supported on Hurd",
		},
		{
			name: "cpu limit rejected",
			s: &SpecGenerator{ContainerResourceConfig: ContainerResourceConfig{
				ResourceLimits: &spec.LinuxResources{CPU: &spec.LinuxCPU{Cpus: "0"}},
			}},
			wantErr: "resource limits are not supported on Hurd",
		},
		{
			name: "cgroup conf rejected",
			s: &SpecGenerator{ContainerResourceConfig: ContainerResourceConfig{
				ResourceLimits: &spec.LinuxResources{Unified: map[string]string{"memory.max": "1M"}},
			}},
			wantErr: "resource limits are not supported on Hurd",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.s.Validate()
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestHurdPodValidateUnsupportedFeatures(t *testing.T) {
	cpus := "0"
	tests := []struct {
		name    string
		p       *PodSpecGenerator
		wantErr string
	}{
		{
			name: "defaults accepted",
			p:    &PodSpecGenerator{PodResourceConfig: PodResourceConfig{ResourceLimits: &spec.LinuxResources{CPU: &spec.LinuxCPU{}}}},
		},
		{
			name: "port mappings rejected",
			p: &PodSpecGenerator{PodNetworkConfig: PodNetworkConfig{
				PortMappings: []types.PortMapping{{HostPort: 8080, ContainerPort: 80}},
			}},
			wantErr: "publishing ports is not supported on Hurd",
		},
		{
			name:    "cgroup parent rejected",
			p:       &PodSpecGenerator{PodCgroupConfig: PodCgroupConfig{CgroupParent: "/foo.slice"}},
			wantErr: "cgroup parent is not supported on Hurd",
		},
		{
			name: "cpu limit rejected",
			p: &PodSpecGenerator{PodResourceConfig: PodResourceConfig{
				ResourceLimits: &spec.LinuxResources{CPU: &spec.LinuxCPU{Cpus: cpus}},
			}},
			wantErr: "pod resource limits are not supported on Hurd",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.p.Validate()
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
	assert.True(t, hasResourceLimits(&spec.LinuxResources{BlockIO: &spec.LinuxBlockIO{Weight: new(uint16)}}))
	assert.False(t, hasResourceLimits(&spec.LinuxResources{}))
}
