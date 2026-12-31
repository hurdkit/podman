//go:build !remote

package generate

import (
	"fmt"

	"github.com/opencontainers/runtime-tools/generate"
	"go.podman.io/common/libimage"
	"go.podman.io/common/pkg/config"
	"go.podman.io/podman/v6/libpod"
	"go.podman.io/podman/v6/pkg/seccomp"
	"go.podman.io/podman/v6/pkg/specgen"
)

// setLabelOpts sets the label options of the SecurityConfig according to the
// input.
func setLabelOpts(_ *specgen.SpecGenerator, _ *libpod.Runtime, _ specgen.Namespace, _ specgen.Namespace) error {
	return nil
}

func securityConfigureGenerator(s *specgen.SpecGenerator, g *generate.Generator, _ *libimage.Image, _ *config.Config) error {
	// Hurd has no libseccomp or host seccomp substrate; containers run
	// seccomp-unconfined under runsc machtrap. Reject profile requests
	// instead of silently dropping them.
	if s.SeccompProfile != "" {
		return fmt.Errorf("inline seccomp profiles are not supported on Hurd: Hurd has no libseccomp and containers run seccomp-unconfined")
	}
	policy, err := seccomp.LookupPolicy(s.SeccompPolicy)
	if err != nil {
		return err
	}
	if policy == seccomp.PolicyImage {
		return fmt.Errorf("seccomp policy %q is not supported on Hurd: Hurd has no libseccomp and containers run seccomp-unconfined", s.SeccompPolicy)
	}
	if s.SeccompProfilePath != "" && s.SeccompProfilePath != "unconfined" {
		return fmt.Errorf("seccomp profile %q is not supported on Hurd: Hurd has no libseccomp and containers run seccomp-unconfined (use seccomp=unconfined)", s.SeccompProfilePath)
	}

	// generate.New("linux") seeds the OCI spec with the generic
	// runtime-tools seccomp allowlist. That profile is stale (it omits
	// preadv2/pwritev2, for example) and no Podman Hurd code replaces it
	// as security_linux.go does. Hurd has no host seccomp and the machtrap
	// platform needs none, so drop the inherited profile rather than
	// silently blocking ordinary Linux syscalls.
	if g.Config.Linux != nil {
		g.Config.Linux.Seccomp = nil
	}

	// If this is a privileged container, change the devfs ruleset to expose all devices.
	if s.IsPrivileged() {
		for k, m := range g.Config.Mounts {
			if m.Type == "devfs" {
				m.Options = []string{
					"ruleset=0",
				}
				g.Config.Mounts[k] = m
			}
		}
	}

	if s.ReadOnlyFilesystem != nil {
		g.SetRootReadonly(*s.ReadOnlyFilesystem)
	}

	return nil
}
