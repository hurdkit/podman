//go:build hurd

package overlay

import (
	"os"
	"path/filepath"

	"github.com/opencontainers/runtime-spec/specs-go"
)

// MountWithOptions on Hurd returns a plain bind mount of the source
// directory at the merge dir's role, because Hurd has no kernel overlayfs
// and podman never mounts on the host (runsc/gofer owns the guest rootfs).
// The caller (libpod mountStorage) treats Type "bind" as already-mounted
// and uses Source as the mountpoint path, exactly like the ForceMount
// path in overlay_linux.go. Writes go straight to the source dir, which
// matches the Hurd no-overlay default everywhere else (commit/build see
// guest writes on the host). Unmount() in overlay.go tolerates the
// non-mounted merge dir (EINVAL ignored), so no Hurd Unmount variant is
// needed; the upper/work dirs stay empty as on the ForceMount path.
func MountWithOptions(contentDir, source, dest string, opts *Options) (mount specs.Mount, err error) {
	if _, err := os.Stat(source); err != nil {
		return mount, err
	}
	_ = os.MkdirAll(filepath.Join(contentDir, "merge"), 0o755)
	mount.Source = source
	mount.Destination = dest
	mount.Type = "bind"
	mount.Options = []string{"bind", "slave"}
	if opts != nil && opts.ReadOnly {
		mount.Options = append(mount.Options, "ro")
	}
	return mount, nil
}
