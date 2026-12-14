//go:build hurd

package env

// Hurd follows the Linux layout for XDG_RUNTIME_DIR resolution;
// reuse the Linux logic by mirroring it here (rootless.IsRootless
// on Hurd falls back to euid==0 check via the !linux path in
// pkg/rootless, so this returns /run for root).
import (
	"go.podman.io/podman/v6/pkg/rootless"
	"go.podman.io/podman/v6/pkg/util"
)

func getRuntimeDir() (string, error) {
	if !rootless.IsRootless() {
		return "/run", nil
	}
	return util.GetRootlessRuntimeDir()
}
