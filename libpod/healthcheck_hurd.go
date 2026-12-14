//go:build !remote && hurd

package libpod

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sirupsen/logrus"
	"go.podman.io/podman/v6/pkg/specgenutil"
)

// Hurd has no systemd, so periodic healthchecks run as a detached
// shell loop per container instead of systemd transient timers
// (healthcheck_linux.go). Podman is daemonless and the CLI process
// that starts the container exits immediately, so the loop must be
// session-detached (Setsid) to outlive it; it re-invokes
// "podman healthcheck run" every interval, exactly like the
// systemd timer unit does on Linux. The loop's pid is tracked in a
// pidfile in the container bundle dir; removeTransientFiles kills
// it, and the loop also self-terminates when its pidfile vanishes
// or the container leaves the running state (crash without cleanup).

const healthCheckLoopMinInterval = time.Second

// hcPidfile returns the pidfile path for the healthcheck loop of
// this container. Startup and regular loops use distinct files so
// recreating one never kills the other.
func (c *Container) hcPidfile(isStartup bool) string {
	name := "healthcheck.pid"
	if isStartup {
		name = "healthcheck-startup.pid"
	}
	return filepath.Join(c.bundlePath(), name)
}

// hcIntervalFor returns the configured probe interval for the
// requested healthcheck flavor, or 0 when no runnable check exists.
func (c *Container) hcIntervalFor(isStartup bool) time.Duration {
	if isStartup {
		if !c.hasStartupHealthCheck() {
			return 0
		}
		return c.config.StartupHealthCheckConfig.Interval
	}
	if !c.HasHealthCheck() || c.config.HealthCheckConfig.Interval == 0 {
		return 0
	}
	return c.config.HealthCheckConfig.Interval
}

// createTimer records nothing on Hurd: the loop is spawned by
// startTimer, mirroring the Linux split where createTimer only
// registers the transient unit. Kept as a no-op for API parity;
// interval parsing happens in startTimer.
func (c *Container) createTimer(_ string, _ bool) error {
	return nil
}

// startTimer spawns the detached healthcheck loop for this
// container. A pre-existing loop (restarted container, double
// start) is replaced so at most one loop runs per flavor.
func (c *Container) startTimer(isStartup bool) error {
	interval := c.hcIntervalFor(isStartup)
	if interval == 0 {
		return nil
	}
	if interval < healthCheckLoopMinInterval {
		interval = healthCheckLoopMinInterval
	}

	podman, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to get path for podman for a health check loop: %w", err)
	}

	pidfile := c.hcPidfile(isStartup)
	if err := c.stopHealthCheckLoop(isStartup); err != nil {
		logrus.Debugf("stopping stale healthcheck loop for %s: %v", c.ID(), err)
	}

	// Global args first so the loop process uses the same storage
	// and config as the invoking CLI (same reason systemd cmd in
	// healthcheck_linux.go carries them).
	args := specgenutil.GlobalPodmanArgs(c.runtime.storageConfig, c.runtime.config, logrus.IsLevelEnabled(logrus.DebugLevel))
	podmanCmd := strings.Join(append([]string{podman}, args...), " ")
	secs := strconv.Itoa(int(interval / time.Second))

	// Loop guards: pidfile must still exist (removeTransientFiles
	// deletes it before killing, and a crashed container leaves
	// the state != running) so an orphaned loop exits on its own.
	script := fmt.Sprintf("while [ -f %s ]; do %s healthcheck run --ignore-result %s >/dev/null 2>&1; [ \"$(%s inspect -f {{.State.Status}} %s 2>/dev/null)\" = \"running\" ] || break; sleep %s; done",
		pidfile, podmanCmd, c.ID(), podmanCmd, c.ID(), secs)

	// Create the pidfile up front: the loop's first guard check
	// requires it, and its pid (written below) is what
	// removeTransientFiles kills.
	if err := os.WriteFile(pidfile, []byte("0"), 0o644); err != nil {
		return fmt.Errorf("writing healthcheck pidfile for %s: %w", c.ID(), err)
	}

	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting healthcheck loop for %s: %w", c.ID(), err)
	}
	// Detached: never Wait. Reap avoidance is fine because the
	// loop is a session leader reparented to init.
	_ = cmd.Process.Release()

	pid := strconv.Itoa(cmd.Process.Pid)
	if err := os.WriteFile(pidfile, []byte(pid), 0o644); err != nil {
		return fmt.Errorf("writing healthcheck loop pid for %s: %w", c.ID(), err)
	}
	c.state.HCUnitName = pidfile
	if err := c.save(); err != nil {
		return fmt.Errorf("saving container %s healthcheck pidfile: %w", c.ID(), err)
	}
	logrus.Debugf("started detached healthcheck loop pid %s for %s every %s", pid, c.ID(), interval)
	return nil
}

// stopHealthCheckLoop kills the loop recorded in the pidfile for
// the requested flavor and removes the pidfile. Missing pidfile is
// not an error (timer never started or already stopped).
func (c *Container) stopHealthCheckLoop(isStartup bool) error {
	pidfile := c.hcPidfile(isStartup)
	raw, err := os.ReadFile(pidfile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	// Remove first: the loop checks pidfile existence each round
	// and exits even if the SIGTERM below races it.
	_ = os.Remove(pidfile)
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
		return fmt.Errorf("killing healthcheck loop pid %d: %w", pid, err)
	}
	return nil
}

// removeTransientFiles stops the detached healthcheck loop for the
// given flavor. The unitName argument carries the pidfile path on
// Hurd (set by startTimer into HCUnitName) but the canonical
// per-flavor pidfile is authoritative, so recreate flows that pass
// the old unit name still kill the right loop.
func (c *Container) removeTransientFiles(_ context.Context, isStartup bool, _ string) error {
	return c.stopHealthCheckLoop(isStartup)
}
