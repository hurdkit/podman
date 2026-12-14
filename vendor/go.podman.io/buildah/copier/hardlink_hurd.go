//go:build hurd

package copier

import "syscall"

// Hurd's syscall.Stat_t has no Dev field; Fsid identifies the
// filesystem, which is the correct same-device key there.
func makeHardlinkDeviceAndInode(st *syscall.Stat_t) hardlinkDeviceAndInode {
	return hardlinkDeviceAndInode{
		device: st.Fsid,
		inode:  st.Ino,
	}
}
