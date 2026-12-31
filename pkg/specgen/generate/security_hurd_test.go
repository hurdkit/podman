//go:build hurd && !remote

package generate

import (
	"testing"

	"github.com/opencontainers/runtime-tools/generate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.podman.io/podman/v6/libpod"
	"go.podman.io/podman/v6/pkg/specgen"
)

// TestHurdSecurityConfigureGenerator verifies that Hurd never emits an OCI
// seccomp profile (the runtime-tools default omits Node/SQLite's
// preadv2/pwritev2) and accepts only the explicit unconfined setting.
func TestHurdSecurityConfigureGenerator(t *testing.T) {
	tests := []struct {
		name    string
		s       *specgen.SpecGenerator
		wantErr string
	}{
		{
			name: "default drops stale allowlist",
			s:    &specgen.SpecGenerator{},
		},
		{
			name: "default policy",
			s:    &specgen.SpecGenerator{ContainerSecurityConfig: specgen.ContainerSecurityConfig{SeccompPolicy: "default"}},
		},
		{
			name: "explicit unconfined",
			s:    &specgen.SpecGenerator{ContainerSecurityConfig: specgen.ContainerSecurityConfig{SeccompProfilePath: "unconfined"}},
		},
		{
			name:    "profile path rejected",
			s:       &specgen.SpecGenerator{ContainerSecurityConfig: specgen.ContainerSecurityConfig{SeccompProfilePath: "/tmp/seccomp.json"}},
			wantErr: "is not supported on Hurd",
		},
		{
			name:    "inline profile rejected",
			s:       &specgen.SpecGenerator{ContainerSecurityConfig: specgen.ContainerSecurityConfig{SeccompProfile: `{"defaultAction":"SCMP_ACT_ALLOW"}`}},
			wantErr: "inline seccomp profiles are not supported on Hurd",
		},
		{
			name:    "image policy rejected",
			s:       &specgen.SpecGenerator{ContainerSecurityConfig: specgen.ContainerSecurityConfig{SeccompPolicy: "image"}},
			wantErr: "is not supported on Hurd",
		},
		{
			name:    "invalid policy rejected",
			s:       &specgen.SpecGenerator{ContainerSecurityConfig: specgen.ContainerSecurityConfig{SeccompPolicy: "invalid"}},
			wantErr: "invalid seccomp policy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, err := generate.New("linux")
			require.NoError(t, err)
			require.NotNil(t, g.Config.Linux)
			require.NotNil(t, g.Config.Linux.Seccomp, "runtime-tools default should seed a profile")

			err = securityConfigureGenerator(tt.s, &g, nil, nil)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Nil(t, g.Config.Linux.Seccomp)
		})
	}
}

func TestHurdDefaultSeccompPathEmpty(t *testing.T) {
	p, err := libpod.DefaultSeccompPath()
	require.NoError(t, err)
	assert.Empty(t, p)
}
