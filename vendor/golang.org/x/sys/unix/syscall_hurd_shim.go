// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build hurd

package unix

// Hurd shim: golang.org/x/sys/unix has no generated zsyscall/zerrors
// for Hurd in this vendored version. Delegate to the stdlib syscall
// package, which is complete for hurd/amd64, and define the handful
// of constants glibc exposes but syscall does not. Values are from
// the Hurd glibc headers (bits/termios.h, bits/ioctls.h, fcntl.h)
// in the x86_64-gnu cross prefix; see types_hurd.go for Termios.

/*
#include <sys/statfs.h>
#include <sys/stat.h>
#include <sys/mman.h>
#include <sys/poll.h>
#include <fcntl.h>
#include <time.h>
#include <unistd.h>
#include <errno.h>
#include <stddef.h>

static int hurd_record_errno(int r, int *errnop) {
	if (r != 0) *errnop = errno;
	return r;
}
static int hurd_statfs(const char *path, void *buf, int *errnop) {
	return hurd_record_errno(statfs(path, (struct statfs *)buf), errnop);
}
static int hurd_mknod(const char *path, unsigned int mode, unsigned long dev, int *errnop) {
	return hurd_record_errno(mknod(path, (mode_t)mode, (dev_t)dev), errnop);
}
static int hurd_mknodat(int dirfd, const char *path, unsigned int mode, unsigned long dev, int *errnop) {
	return hurd_record_errno(mknodat(dirfd, path, (mode_t)mode, (dev_t)dev), errnop);
}
static void hurd_sync_all(void) { sync(); }
static int hurd_chroot(const char *path, int *errnop) {
	return hurd_record_errno(chroot(path), errnop);
}
static int hurd_utimensat(int dirfd, const char *path, const struct timespec *times, int flags, int *errnop) {
	return hurd_record_errno(utimensat(dirfd, path, times, flags), errnop);
}
static int hurd_poll(struct pollfd *fds, unsigned long nfds, int timeout, int *errnop) {
	return hurd_record_errno(poll(fds, (nfds_t)nfds, timeout), errnop);
}
static int hurd_mlock(const void *addr, size_t len, int *errnop) {
	return hurd_record_errno(mlock(addr, len), errnop);
}
static int hurd_munlock(const void *addr, size_t len, int *errnop) {
	return hurd_record_errno(munlock(addr, len), errnop);
}
static int hurd_madvise(void *addr, size_t len, int advice, int *errnop) {
	return hurd_record_errno(madvise(addr, len, advice), errnop);
}
static int hurd_clock_gettime(int clk, struct timespec *tp, int *errnop) {
	return hurd_record_errno(clock_gettime((clockid_t)clk, tp), errnop);
}
*/
import "C"

import (
	"errors"
	"syscall"
	"unsafe"
)

// File open flags and offsets.

// SEEK_SET is the lseek(2) whence for the start of the file. Stdlib
// syscall does not export it on Hurd; the value matches POSIX.
const SEEK_SET = 0

// File type bits, forwarded from syscall.
const (
	S_IFMT   = syscall.S_IFMT
	S_IFSOCK = syscall.S_IFSOCK
	S_IFLNK  = syscall.S_IFLNK
	S_IFREG  = syscall.S_IFREG
	S_IFBLK  = syscall.S_IFBLK
	S_IFDIR  = syscall.S_IFDIR
	S_IFCHR  = syscall.S_IFCHR
	S_IFIFO  = syscall.S_IFIFO
)

// flock(2) operation and lock types, forwarded from syscall.
const (
	F_RDLCK  = syscall.F_RDLCK
	F_WRLCK  = syscall.F_WRLCK
	F_UNLCK  = syscall.F_UNLCK
	F_SETLK  = syscall.F_SETLK
	F_SETLKW = syscall.F_SETLKW
)

// Open flags forwarded from syscall.
const O_CLOEXEC = syscall.O_CLOEXEC

// Socket options forwarded from syscall.
const (
	SOL_SOCKET   = syscall.SOL_SOCKET
	SO_KEEPALIVE = syscall.SO_KEEPALIVE
)

// Terminal flags forwarded from syscall where available.
const (
	IGNBRK = syscall.IGNBRK
	BRKINT = syscall.BRKINT
	PARMRK = syscall.PARMRK
	ISTRIP = syscall.ISTRIP
	INLCR  = syscall.INLCR
	IGNCR  = syscall.IGNCR
	ICRNL  = syscall.ICRNL
	IXON   = syscall.IXON
	OPOST  = syscall.OPOST
	ICANON = syscall.ICANON
	ISIG   = syscall.ISIG
	IEXTEN = syscall.IEXTEN
	CSIZE  = syscall.CSIZE
	PARENB = syscall.PARENB
	CS8    = syscall.CS8
	VMIN   = syscall.VMIN
	VTIME  = syscall.VTIME
)

// ECHO/ECHONL are not exported by stdlib syscall on Hurd. Values are
// from <bits/termios.h>: _ECHO (1<<3), _ECHONL (1<<4) in c_lflag.
const (
	ECHO   = 1 << 3
	ECHONL = 1 << 4
)

// TCGETS/TCSETS are Linux values; on Hurd the termios ioctls are
// TIOCGETA/TIOCSETA (see <bits/ioctls.h>). Define TCGETS/TCSETS as
// aliases so packages selecting the non-BSD path (moby/term) work.
// The numeric values of TIOCGETA/TIOCSETA on Hurd amd64 were taken
// from stdlib syscall (TIOCGETA) and glibc <bits/ioctls.h> (TIOCSETA
// is _IOW('t', 20, struct termios)); callers only pass these to
// IoctlGet/SetTermios, which forwards to ioctl(2).
const (
	TCGETS     = syscall.TIOCGETA // 0x62251713 on Hurd amd64
	TCSETS     = 0xa2251714       // TIOCSETA on Hurd; verified against cross glibc <bits/ioctls.h>
	TIOCSETA   = TCSETS
	TCGETA     = syscall.TIOCGETA
	TIOCGWINSZ = syscall.TIOCGWINSZ
	TIOCSWINSZ = syscall.TIOCSWINSZ
	TIOCGETA   = syscall.TIOCGETA
)

// Flock_t mirrors syscall.Flock_t for Hurd.
type Flock_t = syscall.Flock_t

// Standard fd constants (x/sys/unix exposes these on BSD/Linux;
// Hurd stdlib syscall does not name them).
const (
	Stdin  = 0
	Stdout = 1
	Stderr = 2
)

// WaitStatus mirrors syscall.WaitStatus for Hurd (used by
// buildah run_common.go's runtime runner).
type WaitStatus = syscall.WaitStatus

// Pipe creates a pipe, returning read/write fds. Delegates to
// stdlib syscall.Pipe (Hurd pipe(2) via libc).
func Pipe(fd []int) error {
	return syscall.Pipe(fd)
}

// Read reads from fd. Delegates to stdlib syscall.Read.
func Read(fd int, p []byte) (n int, err error) {
	return syscall.Read(fd, p)
}

// Write writes to fd. Delegates to stdlib syscall.Write.
func Write(fd int, p []byte) (n int, err error) {
	return syscall.Write(fd, p)
}

// Wait4 waits for child processes. Delegates to stdlib
// syscall.Wait4.
func Wait4(pid int, wstatus *WaitStatus, options int, rusage *Rusage) (wpid int, err error) {
	return syscall.Wait4(pid, wstatus, options, rusage)
}

// F_GETFL fcntl command (matches stdlib syscall.F_GETFL on Hurd).
const F_GETFL = syscall.F_GETFL

// WNOHANG wait option (matches stdlib syscall.WNOHANG on Hurd).
const WNOHANG = syscall.WNOHANG

// Rusage mirrors syscall.Rusage for Hurd.
type Rusage = syscall.Rusage

// FcntlInt is the integer-arg fcntl used by x/sys/unix callers.
// Stdlib Hurd exposes Fcntl(fd, cmd, arg) instead.
func FcntlInt(fd uintptr, cmd int, arg int) (int, error) {
	return syscall.Fcntl(int(fd), cmd, arg)
}

// SetNonblock toggles O_NONBLOCK via fcntl.
func SetNonblock(fd int, nonblocking bool) error {
	return syscall.SetNonblock(fd, nonblocking)
}

// Open opens a file. Signature matches x/sys/unix Open on other OSes.
func Open(path string, mode int, perm uint32) (int, error) {
	return syscall.Open(path, mode, perm)
}

// Close closes a file descriptor.
func Close(fd int) error {
	return syscall.Close(fd)
}

// Getuid returns the real user ID.
func Getuid() int {
	return syscall.Getuid()
}

// Getgid returns the real group ID.
func Getgid() int {
	return syscall.Getgid()
}

// FcntlFlock performs flock via fcntl.
func FcntlFlock(fd uintptr, cmd int, lk *Flock_t) error {
	return syscall.FcntlFlock(fd, cmd, lk)
}

// SetsockoptInt sets a socket option.
func SetsockoptInt(fd, level, opt int, value int) error {
	return syscall.SetsockoptInt(fd, level, opt, value)
}

// Major returns the major component of a device number using the
// glibc encoding (same as Linux; Hurd dev_t layout matches).
func Major(dev uint64) uint32 {
	major := uint32((dev & 0x00000000000fff00) >> 8)
	major |= uint32((dev & 0xfffff00000000000) >> 32)
	return major
}

// Minor returns the minor component of a device number.
func Minor(dev uint64) uint32 {
	minor := uint32((dev & 0x00000000000000ff) >> 0)
	minor |= uint32((dev & 0x00000ffffff00000) >> 12)
	return minor
}

// Mkdev returns a device number from major/minor.
func Mkdev(major, minor uint32) uint64 {
	dev := (uint64(major) & 0x00000fff) << 8
	dev |= (uint64(major) & 0xfffff000) << 32
	dev |= (uint64(minor) & 0x000000ff) << 0
	dev |= (uint64(minor) & 0xffffff00) << 12
	return dev
}

// *at(2) flags and access modes. AT_FDCWD matches stdlib syscall;
// the rest are from glibc <fcntl.h> (AT_EACCESS == AT_REMOVEDIR).
const (
	AT_FDCWD            = syscall.AT_FDCWD
	AT_SYMLINK_NOFOLLOW = 0x100
	AT_REMOVEDIR        = 0x200
	AT_EACCESS          = 0x200
	AT_SYMLINK_FOLLOW   = 0x400
	AT_NO_AUTOMOUNT     = 0x800
	AT_EMPTY_PATH       = 0x1000
)

// Access modes (from glibc <fcntl.h>; stdlib only exports F_OK on
// Hurd) and open flags forwarded from syscall.
const (
	F_OK       = syscall.F_OK
	X_OK       = 1
	W_OK       = 2
	R_OK       = 4
	O_RDONLY   = syscall.O_RDONLY
	O_WRONLY   = syscall.O_WRONLY
	O_RDWR     = syscall.O_RDWR
	O_NOFOLLOW = syscall.O_NOFOLLOW
	O_NONBLOCK = syscall.O_NONBLOCK
)

// Setuid/setgid/sticky bits forwarded from syscall.
const (
	S_ISUID = syscall.S_ISUID
	S_ISGID = syscall.S_ISGID
	S_ISVTX = syscall.S_ISVTX
)

// Errno aliases used by storage/pkg/mount's unmount retry loop.
type Errno = syscall.Errno

const (
	EBUSY  = syscall.EBUSY
	EINVAL = syscall.EINVAL
	EIO    = syscall.EIO
)

// Timespec mirrors syscall.Timespec for Hurd.
type Timespec = syscall.Timespec

// Faccessat checks access relative to a directory fd.
func Faccessat(dirfd int, path string, mode uint32, flags int) error {
	return syscall.Faccessat(dirfd, path, mode, flags)
}

// Openat opens a file relative to a directory fd.
func Openat(dirfd int, path string, flags int, mode uint32) (int, error) {
	return syscall.Openat(dirfd, path, flags, mode)
}

// Fchmodat changes mode relative to a directory fd.
func Fchmodat(dirfd int, path string, mode uint32, flags int) error {
	return syscall.Fchmodat(dirfd, path, mode, flags)
}

// NsecToTimespec converts nanoseconds to a Timespec.
func NsecToTimespec(nsec int64) Timespec {
	return syscall.NsecToTimespec(nsec)
}

// ENOSYS forwarded from syscall for callers that treat it as "skip".
const ENOSYS = syscall.ENOSYS

// O_DIRECTORY forwarded from syscall.
const O_DIRECTORY = syscall.O_DIRECTORY

// Umask sets the process umask.
func Umask(mask int) int {
	return syscall.Umask(mask)
}

// Fchmod changes file mode by fd.
func Fchmod(fd int, mode uint32) error {
	return syscall.Fchmod(fd, mode)
}

// UtimesNanoAt sets access/modification times relative to a dir fd
// via glibc utimensat (cgo). Stdlib Hurd keeps its utimensat
// wrapper unexported (UtimesNano only, AT_FDCWD, no flags).
func UtimesNanoAt(dirfd int, path string, ts []Timespec, flags int) error {
	if len(ts) != 2 {
		return syscall.EINVAL
	}
	cpath, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	var eno C.int
	r := C.hurd_utimensat(C.int(dirfd), (*C.char)(unsafe.Pointer(cpath)), (*C.struct_timespec)(unsafe.Pointer(&ts[0])), C.int(flags), &eno)
	if r != 0 {
		return syscall.Errno(eno)
	}
	return nil
}

// Mknod creates a filesystem node via glibc mknod (cgo). Stdlib
// Hurd has no wrapper. Signature matches x/sys/unix on
// Linux/Darwin: dev is int.
func Mknod(path string, mode uint32, dev int) error {
	cpath, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	var eno C.int
	if r := C.hurd_mknod((*C.char)(unsafe.Pointer(cpath)), C.uint(mode), C.ulong(uint64(dev)), &eno); r != 0 {
		return syscall.Errno(eno)
	}
	return nil
}

// Mknodat is the dirfd-relative form of Mknod.
func Mknodat(dirfd int, path string, mode uint32, dev int) error {
	cpath, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	var eno C.int
	if r := C.hurd_mknodat(C.int(dirfd), (*C.char)(unsafe.Pointer(cpath)), C.uint(mode), C.ulong(uint64(dev)), &eno); r != 0 {
		return syscall.Errno(eno)
	}
	return nil
}

// Sync flushes all filesystems via glibc sync (cgo). No stdlib
// Hurd wrapper exists.
func Sync() error {
	C.hurd_sync_all()
	return nil
}

// Pread reads at an offset without changing the file position.
func Pread(fd int, p []byte, offset int64) (int, error) {
	return syscall.Pread(fd, p, offset)
}

// Pwrite writes at an offset without changing the file position.
func Pwrite(fd int, p []byte, offset int64) (int, error) {
	return syscall.Pwrite(fd, p, offset)
}

// Linkat creates a hard link relative to directory fds.
func Linkat(olddirfd int, oldpath string, newdirfd int, newpath string, flag int) error {
	return syscall.Linkat(olddirfd, oldpath, newdirfd, newpath, flag)
}

// ENOSPC forwarded from syscall.
const ENOSPC = syscall.ENOSPC

// Fchdir changes directory by fd.
func Fchdir(fd int) error {
	return syscall.Fchdir(fd)
}

// Chdir changes directory.
func Chdir(path string) error {
	return syscall.Chdir(path)
}

// Chroot changes root directory via glibc chroot (cgo). Stdlib
// Hurd exports no Chroot wrapper (the Hurd translator model
// discourages it, but the syscall exists and buildah's copier
// needs it for chroot isolation).
func Chroot(path string) error {
	cpath, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	var eno C.int
	if r := C.hurd_chroot((*C.char)(unsafe.Pointer(cpath)), &eno); r != 0 {
		return syscall.Errno(eno)
	}
	return nil
}

// Mkfifo creates a named pipe.
func Mkfifo(path string, mode uint32) error {
	return syscall.Mkfifo(path, mode)
}

// Timeval mirrors syscall.Timeval for Hurd.
type Timeval = syscall.Timeval

// NsecToTimeval converts nanoseconds to a Timeval.
func NsecToTimeval(nsec int64) Timeval {
	return syscall.NsecToTimeval(nsec)
}

// Lutimes sets times on a path without following symlinks, via
// glibc utimensat(AT_SYMLINK_NOFOLLOW) (cgo). Timeval.Usec is
// converted to nanoseconds; UTIME_OMIT sentinel passes through.
func Lutimes(path string, ts []Timeval) error {
	if len(ts) != 2 {
		return syscall.EINVAL
	}
	// UTIME_OMIT sentinel (1<<30)-2 in nsec field means "leave
	// unchanged" per POSIX; glibc utimensat handles it natively.
	tts := [2]C.struct_timespec{
		{tv_sec: C.long(ts[0].Sec), tv_nsec: C.long(ts[0].Usec) * 1000},
		{tv_sec: C.long(ts[1].Sec), tv_nsec: C.long(ts[1].Usec) * 1000},
	}
	cpath, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	var eno C.int
	// AT_SYMLINK_NOFOLLOW=0x100 on Hurd (see shim consts above).
	if r := C.hurd_utimensat(-100, (*C.char)(unsafe.Pointer(cpath)), (*C.struct_timespec)(unsafe.Pointer(&tts[0])), 0x100, &eno); r != 0 {
		return syscall.Errno(eno)
	}
	return nil
}

// Utsname mirrors syscall.Utsname for Hurd.
type Utsname = syscall.Utsname

// Uname fills buf with system information.
func Uname(buf *Utsname) error {
	return syscall.Uname(buf)
}

// Unmount is unsupported on Hurd: there is no umount(2); filesystem
// detachment goes through the translator manager. Return ENOSYS so
// callers (storage/pkg/mount) surface a clear error instead of
// silently succeeding. The remote client never calls this; it is
// only needed so the package compiles for GOOS=hurd.
func Unmount(target string, flags int) error {
	// Return the ENOSYS errno itself (not a formatted error) so
	// callers' errors.Is(err, ENOSYS) / errno comparisons work:
	// storage/pkg/mount's retry loop switches on err values
	// (EBUSY/EINVAL), and a generic error would be misreported
	// as a hard umount failure instead of "unsupported".
	return syscall.ENOSYS
}

// --- File is included by the local-engine (libpod) build too. ---

// Stat_t mirrors syscall.Stat_t for Hurd.
type Stat_t = syscall.Stat_t

// Lstat stats a path without following symlinks.
func Lstat(path string, stat *Stat_t) error {
	return syscall.Lstat(path, stat)
}

// Unlinkat removes a path relative to a directory fd.
func Unlinkat(dirfd int, path string, flags int) error {
	return syscall.Unlinkat(dirfd, path, flags)
}

// Symlinkat creates a symlink relative to a directory fd.
func Symlinkat(target string, dirfd int, link string) error {
	return syscall.Symlinkat(target, dirfd, link)
}

// Rlimit mirrors syscall.Rlimit for Hurd.
type Rlimit = syscall.Rlimit

// Getrlimit returns resource limits.
func Getrlimit(resource int, lim *Rlimit) error {
	return syscall.Getrlimit(resource, lim)
}

// Setrlimit sets resource limits.
func Setrlimit(resource int, lim *Rlimit) error {
	return syscall.Setrlimit(resource, lim)
}

// Signal mirrors syscall.Signal for Hurd.
type Signal = syscall.Signal

// Kill sends a signal to a process.
func Kill(pid int, sig Signal) error {
	return syscall.Kill(pid, sig)
}

// ESRCH forwarded from syscall.
const ESRCH = syscall.ESRCH

// Mmap maps memory. PROT_/MAP_ constants are in the const block below.
func Mmap(fd int, offset int64, length int, prot int, flags int) ([]byte, error) {
	return syscall.Mmap(fd, offset, length, prot, flags)
}

// Munmap unmaps memory.
func Munmap(b []byte) error {
	return syscall.Munmap(b)
}

// PROT_* and MAP_* memory protection/flags. Values verified against
// stdlib Hurd zerrors (MAP_SHARED=0x10, PROT_READ=0x4 seen there);
// the rest match glibc <sys/mman.h> on Hurd — only PROT values that
// diverge from Linux would break, and none do for these constants.
const (
	PROT_NONE   = syscall.PROT_NONE
	PROT_READ   = syscall.PROT_READ
	PROT_WRITE  = syscall.PROT_WRITE
	PROT_EXEC   = syscall.PROT_EXEC
	MAP_SHARED  = syscall.MAP_SHARED
	MAP_PRIVATE = syscall.MAP_PRIVATE
	MAP_FIXED   = syscall.MAP_FIXED
	MAP_ANON    = syscall.MAP_ANON
)

// Madvise advises the kernel on memory behavior via glibc
// madvise (cgo). Note the Go runtime's Hurd madvise stub always
// fails; this is x/sys-level madvise for bbolt etc., a different
// call site that glibc Hurd does implement.
func Madvise(b []byte, advice int) error {
	if len(b) == 0 {
		return nil
	}
	var eno C.int
	if r := C.hurd_madvise(unsafe.Pointer(&b[0]), C.size_t(len(b)), C.int(advice), &eno); r != 0 {
		return syscall.Errno(eno)
	}
	return nil
}

// Mlock/Munlock lock/unlock pages via glibc (cgo). No stdlib
// Hurd wrappers exist; bbolt mmap locking uses these.
func Mlock(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	var eno C.int
	if r := C.hurd_mlock(unsafe.Pointer(&b[0]), C.size_t(len(b)), &eno); r != 0 {
		return syscall.Errno(eno)
	}
	return nil
}

func Munlock(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	var eno C.int
	if r := C.hurd_munlock(unsafe.Pointer(&b[0]), C.size_t(len(b)), &eno); r != 0 {
		return syscall.Errno(eno)
	}
	return nil
}

// Clock IDs. Hurd glibc values: CLOCK_REALTIME=0, CLOCK_MONOTONIC=1
// (verified by disassembling a cross-built probe; same as POSIX).
const (
	CLOCK_REALTIME           = 0
	CLOCK_MONOTONIC          = 1
	CLOCK_MONOTONIC_RAW      = 4
	CLOCK_MONOTONIC_COARSE   = 6
	CLOCK_BOOTTIME           = 7
	CLOCK_REALTIME_COARSE    = 5
	CLOCK_PROCESS_CPUTIME_ID = 2
	CLOCK_THREAD_CPUTIME_ID  = 3
)

// --- Socket control messages (notifyproxy, sdnotify) ---
//
// Stdlib Hurd syscall already implements Sendmsg/Recvmsg over libc;
// x/sys/unix callers additionally need the CMSG helpers. Implement
// them here over the stdlib Cmsghdr layout (Len uint32, no padding
// on Hurd amd64; SizeofCmsghdr=12) instead of widening
// sockcmsg_unix.go, whose alignment helpers assume 8-byte words.

// Cmsghdr mirrors syscall.Cmsghdr for Hurd.
type Cmsghdr = syscall.Cmsghdr

// SocketControlMessage mirrors x/sys/unix on other OSes.
type SocketControlMessage struct {
	Header Cmsghdr
	Data   []byte
}

// Sockaddr mirrors syscall.Sockaddr for Hurd.
type Sockaddr = syscall.Sockaddr

const (
	EXDEV      = syscall.EXDEV
	EAGAIN     = syscall.EAGAIN
	MSG_CTRUNC = syscall.MSG_CTRUNC
	SCM_RIGHTS = syscall.SCM_RIGHTS
)

const sizeOfCmsghdrHurd = 12 // syscall.SizeofCmsghdr on Hurd amd64

func cmsgAlignHurd(n int) int {
	// CMSG_ALIGN on Hurd amd64 rounds up to sizeof(uint32)=4? glibc
	// uses 8-byte alignment on x86_64 (sizeof(size_t)). x/sys uses
	// cmsgAlignOf based on unsafe.Sizeof. Mirror stdlib: align to 8.
	const align = 8
	if n%align == 0 {
		return n
	}
	return n + align - n%align
}

// CmsgSpace returns space required for cmsgs.
func CmsgSpace(datalen int) int {
	return cmsgAlignHurd(sizeOfCmsghdrHurd) + cmsgAlignHurd(datalen)
}

// CmsgLen returns value to store in Len field.
func CmsgLen(datalen int) int {
	return cmsgAlignHurd(sizeOfCmsghdrHurd) + datalen
}

// UnixRights encodes fds as a SCM_RIGHTS control message.
func UnixRights(fds ...int) []byte {
	if len(fds) == 0 {
		return nil
	}
	buf := make([]byte, CmsgSpace(len(fds)*4))
	h := (*Cmsghdr)(unsafe.Pointer(&buf[0]))
	h.Len = uint32(CmsgLen(len(fds) * 4))
	h.Level = SOL_SOCKET
	h.Type = SCM_RIGHTS
	// fds follow the header at CMSG_DATA offset (aligned header size)
	copyDataFdsHurd(buf, fds)
	return buf
}

func copyDataFdsHurd(buf []byte, fds []int) {
	off := cmsgAlignHurd(sizeOfCmsghdrHurd)
	for i, fd := range fds {
		// little-endian int32 write; Hurd amd64 is LE
		b := buf[off+i*4:]
		b[0] = byte(fd)
		b[1] = byte(fd >> 8)
		b[2] = byte(fd >> 16)
		b[3] = byte(fd >> 24)
	}
}

// ParseSocketControlMessage parses cmsgs from b.
func ParseSocketControlMessage(b []byte) ([]SocketControlMessage, error) {
	var msgs []SocketControlMessage
	dataOffset := cmsgAlignHurd(sizeOfCmsghdrHurd)
	for len(b) >= dataOffset {
		h := (*Cmsghdr)(unsafe.Pointer(&b[0]))
		if h.Len < uint32(dataOffset) || int(h.Len) > len(b) {
			return nil, errors.New("unix: invalid control message length")
		}
		dataLen := int(h.Len) - dataOffset
		data := make([]byte, dataLen)
		copy(data, b[dataOffset:int(h.Len)])
		msgs = append(msgs, SocketControlMessage{Header: *h, Data: data})
		// advance by aligned length
		adv := cmsgAlignHurd(int(h.Len))
		if adv >= len(b) {
			break
		}
		b = b[adv:]
	}
	return msgs, nil
}

// ParseUnixRights extracts fds from a SCM_RIGHTS message.
func ParseUnixRights(m *SocketControlMessage) ([]int, error) {
	if m.Header.Level != SOL_SOCKET || m.Header.Type != SCM_RIGHTS {
		return nil, errors.New("unix: not a SCM_RIGHTS message")
	}
	n := len(m.Data) / 4
	fds := make([]int, n)
	for i := 0; i < n; i++ {
		d := m.Data[i*4:]
		fds[i] = int(d[0]) | int(d[1])<<8 | int(d[2])<<16 | int(d[3])<<24
	}
	return fds, nil
}

// Sendmsg sends data + control message.
func Sendmsg(fd int, p, oob []byte, to Sockaddr, flags int) error {
	return syscall.Sendmsg(fd, p, oob, to, flags)
}

// Recvmsg receives data + control message.
func Recvmsg(fd int, p, oob []byte, flags int) (n, oobn int, recvflags int, from Sockaddr, err error) {
	return syscall.Recvmsg(fd, p, oob, flags)
}

// Statfs_t mirrors syscall.Statfs_t for Hurd.
type Statfs_t = syscall.Statfs_t

// Statfs reports filesystem statistics via the same cgo ioctl
// helper file as syscall_hurd.go (included in package). The C
// struct statfs layout matches syscall.Statfs_t on Hurd amd64
// (16-word RPC structure, see glibc <bits/statfs.h>).
func Statfs(path string, buf *Statfs_t) error {
	cpath, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	var eno C.int
	r := C.hurd_statfs((*C.char)(unsafe.Pointer(cpath)), unsafe.Pointer(buf), &eno)
	if r != 0 {
		return syscall.Errno(eno)
	}
	return nil
}

// PollFd mirrors syscall.PollFd for Hurd.
type PollFd = syscall.PollFd

// Poll event bits from Hurd glibc <sys/poll.h>: POLLIN=01 (octal),
// POLLOUT=04, POLLERR=010, POLLHUP=020, POLLNVAL=040.
const (
	POLLIN   = 0x1
	POLLPRI  = 0x2
	POLLOUT  = 0x4
	POLLERR  = 0x8
	POLLHUP  = 0x10
	POLLNVAL = 0x20
)

// Poll waits for events on fds via glibc poll (cgo). Stdlib
// Hurd exports no Poll wrapper (the runtime netpoller calls libc
// poll internally via netpollWait). libpod's caller
// (waitForConmonExit) polls a pidfd; Hurd has no pidfd so
// getConmonPidFd returns -1 there and the Kill(pid,0) fallback
// runs — Poll is implemented regardless for correctness.
func Poll(fds []PollFd, timeout int) (int, error) {
	if len(fds) == 0 {
		// poll with no fds is a sleep; glibc handles timeout<0 as
		// infinite wait, which would hang. x/sys callers always
		// pass >=1 fd (pidfd watcher). Return ready=0 via timeout
		// path by delegating with a null set.
		var eno C.int
		r := C.hurd_poll(nil, 0, C.int(timeout), &eno)
		if r < 0 {
			return 0, syscall.Errno(eno)
		}
		return int(r), nil
	}
	var eno C.int
	r := C.hurd_poll((*C.struct_pollfd)(unsafe.Pointer(&fds[0])), C.ulong(len(fds)), C.int(timeout), &eno)
	if r < 0 {
		return 0, syscall.Errno(eno)
	}
	return int(r), nil
}

// SIGKILL/EINTR/ENOTEMPTY forwarded from syscall.
const (
	SIGKILL   = syscall.SIGKILL
	EINTR     = syscall.EINTR
	ENOTEMPTY = syscall.ENOTEMPTY
)

// Mkdirat creates a directory relative to a directory fd.
func Mkdirat(dirfd int, path string, mode uint32) error {
	return syscall.Mkdirat(dirfd, path, mode)
}

// Fchownat changes ownership relative to a directory fd.
func Fchownat(dirfd int, path string, uid int, gid int, flags int) error {
	return syscall.Fchownat(dirfd, path, uid, gid, flags)
}

// RLIMIT_* resource constants forwarded from syscall (values in
// stdlib zerrors_hurd_amd64.go; RLIMIT_NOFILE=8 on Hurd).
const (
	RLIMIT_CPU    = syscall.RLIMIT_CPU
	RLIMIT_FSIZE  = syscall.RLIMIT_FSIZE
	RLIMIT_DATA   = syscall.RLIMIT_DATA
	RLIMIT_STACK  = syscall.RLIMIT_STACK
	RLIMIT_CORE   = syscall.RLIMIT_CORE
	RLIMIT_NOFILE = syscall.RLIMIT_NOFILE
	RLIMIT_AS     = syscall.RLIMIT_AS
)

// Hurd glibc <bits/resource.h> enum order: CPU=0, FSIZE=1, DATA=2,
// STACK=3, CORE=4, RSS=5, MEMLOCK=6, NPROC=7, OFILE/NOFILE=8,
// SBSIZE=9, AS=10. Stdlib zerrors only generated a subset; define
// the missing ones with glibc values. RLIMIT_LOCKS has no Hurd
// resource; use a value outside the enum (11) so Getrlimit fails
// with EINVAL and libpod keeps its default — never alias NOFILE.
const (
	RLIMIT_RSS     = 5
	RLIMIT_MEMLOCK = 6
	RLIMIT_NPROC   = 7
	RLIMIT_SBSIZE  = 9
	RLIMIT_LOCKS   = 11
)

// ENOTSUP/EPERM forwarded from syscall (selinux label checks).
const (
	ENOTSUP = syscall.ENOTSUP
	EPERM   = syscall.EPERM
)

// --- Sockets and signals (oci_util bindPort, conmon pipe) ---

// AF_LOCAL/AF_UNIX and SOCK_* forwarded from syscall.
const (
	AF_LOCAL       = syscall.AF_LOCAL
	AF_UNIX        = syscall.AF_UNIX
	SOCK_STREAM    = syscall.SOCK_STREAM
	SOCK_DGRAM     = syscall.SOCK_DGRAM
	SOCK_SEQPACKET = syscall.SOCK_SEQPACKET
	SOCK_RAW       = syscall.SOCK_RAW
	SOCK_CLOEXEC   = syscall.SOCK_CLOEXEC
	EAFNOSUPPORT   = syscall.EAFNOSUPPORT
)

// SIGTERM forwarded from syscall.
const SIGTERM = syscall.SIGTERM

// Socket creates a socket.
func Socket(domain, typ, proto int) (int, error) {
	return syscall.Socket(domain, typ, proto)
}

// Socketpair creates a connected socket pair.
func Socketpair(domain, typ, proto int) ([2]int, error) {
	return syscall.Socketpair(domain, typ, proto)
}

// Bind binds a socket to sa.
func Bind(fd int, sa Sockaddr) error {
	return syscall.Bind(fd, sa)
}

// SignalName returns the signal name for s. Stdlib Hurd has no
// table; cover the signals libpod logs about (stop/kill paths).
// Unknown signals return "" and callers print the number.
func SignalName(s syscall.Signal) string {
	switch s {
	case syscall.SIGHUP:
		return "SIGHUP"
	case syscall.SIGINT:
		return "SIGINT"
	case syscall.SIGQUIT:
		return "SIGQUIT"
	case syscall.SIGILL:
		return "SIGILL"
	case syscall.SIGTRAP:
		return "SIGTRAP"
	case syscall.SIGABRT:
		return "SIGABRT"
	case syscall.SIGBUS:
		return "SIGBUS"
	case syscall.SIGFPE:
		return "SIGFPE"
	case syscall.SIGKILL:
		return "SIGKILL"
	case syscall.SIGUSR1:
		return "SIGUSR1"
	case syscall.SIGSEGV:
		return "SIGSEGV"
	case syscall.SIGUSR2:
		return "SIGUSR2"
	case syscall.SIGPIPE:
		return "SIGPIPE"
	case syscall.SIGALRM:
		return "SIGALRM"
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGCHLD:
		return "SIGCHLD"
	case syscall.SIGCONT:
		return "SIGCONT"
	case syscall.SIGSTOP:
		return "SIGSTOP"
	case syscall.SIGTSTP:
		return "SIGTSTP"
	}
	return ""
}

// Address families and socket types for bindPort (oci_util.go).
const (
	AF_INET      = syscall.AF_INET
	AF_INET6     = syscall.AF_INET6
	IPPROTO_IPV6 = syscall.IPPROTO_IPV6
	IPV6_V6ONLY  = syscall.IPV6_V6ONLY
)

// SockaddrInet4/SockaddrInet6 mirror syscall layouts for Hurd.
type SockaddrInet4 = syscall.SockaddrInet4
type SockaddrInet6 = syscall.SockaddrInet6

// Listen marks a socket as accepting connections.
func Listen(s int, backlog int) error {
	return syscall.Listen(s, backlog)
}

// SIGINT forwarded from syscall.
const SIGINT = syscall.SIGINT

// MNT_FORCE: Hurd has no mount flags (no mount(2)). Defined as 0
// so cloned FreeBSD unmount helpers compile; Unmount itself is
// the ENOSYS stub above and ignores flags.
const MNT_FORCE = 0

// Permission bits forwarded from syscall.
const (
	S_IRUSR = syscall.S_IRUSR
	S_IWUSR = syscall.S_IWUSR
	S_IXUSR = syscall.S_IXUSR
	S_IRWXU = syscall.S_IRWXU
)

// Open flags and ELOOP forwarded from syscall.
const (
	O_CREAT = syscall.O_CREAT
	O_TRUNC = syscall.O_TRUNC
	ELOOP   = syscall.ELOOP
)

// MADV_* advice constants forwarded from syscall.
const (
	MADV_NORMAL     = syscall.MADV_NORMAL
	MADV_RANDOM     = syscall.MADV_RANDOM
	MADV_SEQUENTIAL = syscall.MADV_SEQUENTIAL
	MADV_WILLNEED   = syscall.MADV_WILLNEED
	MADV_DONTNEED   = syscall.MADV_DONTNEED
)

// ClockGettime returns the current time for the given clock via
// glibc clock_gettime (cgo), all clocks including MONOTONIC.
// Stdlib Hurd exports no ClockGettime wrapper.
func ClockGettime(clk int, ts *Timespec) error {
	var eno C.int
	if r := C.hurd_clock_gettime(C.int(clk), (*C.struct_timespec)(unsafe.Pointer(ts)), &eno); r != 0 {
		return syscall.Errno(eno)
	}
	return nil
}
