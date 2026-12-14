//go:build hurd

package images

import (
	"os"
	"syscall"
)

func checkHardLink(fi os.FileInfo) (devino, bool) {
	st := fi.Sys().(*syscall.Stat_t)
	// Hurd's Stat_t has no Dev; Fsid identifies the filesystem.
	return devino{
		Dev: st.Fsid,
		Ino: st.Ino,
	}, st.Nlink > 1
}
