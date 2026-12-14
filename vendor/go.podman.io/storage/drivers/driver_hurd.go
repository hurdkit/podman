//go:build hurd

package graphdriver

// Hurd has no mount(2); overlay/btrfs/zfs drivers are unavailable.
// vfs (plain copy) is the only supported driver. Explicit
// priority is required: New() skips vfs when DriverPriority is
// empty, so listing it here as the default Priority is what
// makes auto-selection find it (see driver.go New()).
var Priority = []string{
	"vfs",
}

// GetFSMagic returns the filesystem id given the path. Hurd
// translators do not expose Linux fs magics; vfs does not check.
func GetFSMagic(rootpath string) (FsMagic, error) {
	return FsMagicUnsupported, nil
}

// NewDefaultChecker returns a checker that reports nothing mounted
// (Hurd has no mount table in the Linux sense).
func NewDefaultChecker() Checker {
	return &hurdChecker{}
}

type hurdChecker struct{}

func (c *hurdChecker) IsMounted(path string) bool {
	return false
}

// Mounted reports whether mountPath is mounted with fsType.
// Always false on Hurd (no mount table); vfs does not depend on it.
func Mounted(fsType FsMagic, mountPath string) (bool, error) {
	return false, nil
}
