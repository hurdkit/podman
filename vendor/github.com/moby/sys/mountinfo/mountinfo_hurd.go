//go:build hurd

package mountinfo

import (
	"os"
)

// Hurd has no mount table and no mount(2); storage's vfs driver
// "mounts" are plain directories. parseMountTable therefore
// reports an empty table, which makes RecursiveUnmount a no-op
// (correct for vfs) and is only reached by callers that probe
// real mounts on Linux.
func parseMountTable(_ FilterFunc) ([]*Info, error) {
	return nil, nil
}

// mounted answers the vfs-equivalent question storage asks:
// does this mountpoint path currently exist as a directory?
// Hurd Stat_t has no Dev field to compare against the parent,
// and there are no bind mounts to detect.
func mounted(path string) (bool, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return fi.IsDir(), nil
}
