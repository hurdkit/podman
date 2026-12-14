//go:build hurd

package config

// Hurd defaults mirror Linux paths (no cgroups/shm semantics differ enough
// to matter for the remote client, which never uses these locally).
func getDefaultCgroupsMode() string {
	// Hurd has no cgroupfs; containers must run with cgroups
	// disabled (runsc accepts --cgroup-manager=disabled).
	return "disabled"
}

func getDefaultLockType() string {
	// Hurd has no POSIX shm segment locking usable here (Mach
	// ports instead); file locks are the portable default.
	return "file"
}

func getLibpodTmpDir() string {
	return "/run/libpod"
}

// getDefaultMachineVolumes returns default mounted volumes (possibly with env vars, which will be expanded).
func getDefaultMachineVolumes() []string {
	return []string{"$HOME:$HOME"}
}

var defaultHelperBinariesDir = []string{
	"/usr/local/libexec/podman",
	"/usr/local/lib/podman",
	"/usr/libexec/podman",
	"/usr/lib/podman",
}
