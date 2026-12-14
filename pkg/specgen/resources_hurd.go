//go:build hurd

package specgen

import (
	"go.podman.io/common/pkg/config"
)

// Hurd has no cgroups; pids limits are not enforced. Mirror the
// FreeBSD no-op (runsc enforces its own resource accounting).
func (s *SpecGenerator) InitResourceLimits(_ *config.Config) {
}
