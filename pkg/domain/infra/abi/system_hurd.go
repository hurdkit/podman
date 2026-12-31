//go:build !remote

package abi

import (
	"context"
	"errors"

	"go.podman.io/podman/v6/pkg/rootless"
)

// Default path for system runtime state. Hurd uses /run like Linux.
const defaultRunPath = "/run"

// SetupRootless fails early on Hurd: rootless userns setup is Linux-only.
func (ic *ContainerEngine) SetupRootless(_ context.Context, _ bool, _ string) error {
	if rootless.IsRootless() {
		return errors.New("rootless mode is not supported on Hurd - run podman as root")
	}
	return nil
}
