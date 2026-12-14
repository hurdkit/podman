//go:build hurd

package graphdriver

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// chrootOrChdir on Hurd: stdlib syscall has no Chroot wrapper and
// the Hurd translator model discourages chroot; fall back to
// chdir, which is what the non-root path does on other OSes.
// The x/sys/unix Hurd shim's Chroot returns ENOSYS, so call it
// only to surface that clearly when chroot was explicitly asked for.
func chrootOrChdir(path string) error {
	if err := unix.Chroot(path); err != nil {
		return fmt.Errorf("chrooting to %q: %w", path, err)
	}
	if err := syscall.Chdir(string(os.PathSeparator)); err != nil {
		return fmt.Errorf("changing to %q: %w", path, err)
	}
	return nil
}
