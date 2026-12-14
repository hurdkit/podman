//go:build !remote

package abi

import "context"

// Default path for system runtime state. Hurd uses /run like Linux.
const defaultRunPath = "/run"

// SetupRootless is a NOP on hurd: rootless userns setup is Linux-only.
func (ic *ContainerEngine) SetupRootless(_ context.Context, _ bool, _ string) error {
	return nil
}
