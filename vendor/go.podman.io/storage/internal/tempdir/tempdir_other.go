//go:build !hurd

package tempdir

import "os"

func hurdDirRenameBroken() bool { return false }

func isDirectory(path string) (bool, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return fi.IsDir(), nil
}
