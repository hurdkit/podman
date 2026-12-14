//go:build !remote && hurd

package libpod

import "context"

// Hurd has no systemd; healthcheck timers are no-ops, matching
// the !systemd Linux stubs. Healthchecks themselves run via
// exec, not timers.
func (c *Container) createTimer(_ string, _ bool) error {
	return nil
}

func (c *Container) startTimer(_ bool) error {
	return nil
}

func (c *Container) removeTransientFiles(_ context.Context, _ bool, _ string) error {
	return nil
}
