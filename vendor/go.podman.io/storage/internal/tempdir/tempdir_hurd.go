//go:build hurd

package tempdir

import "os"

// hurdDirRenameBroken reports whether directory rename(2) hangs on
// this platform. It does on GNU/Hurd filesystem translators
// (verified in-guest: empty and populated dirs, same- and
// cross-directory renames, tmpfs and ext2fs; file renames work).
// Kept as a function so the workaround in StageDeletion stays
// in one place if Hurd fixes rename.
func hurdDirRenameBroken() bool { return true }

func isDirectory(path string) (bool, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return fi.IsDir(), nil
}
