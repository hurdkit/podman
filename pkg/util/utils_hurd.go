//go:build hurd

package util

import (
	"errors"
	"os"

	spec "github.com/opencontainers/runtime-spec/specs-go"
	"github.com/opencontainers/runtime-tools/generate"
	"golang.org/x/sys/unix"
)

// GetContainerPidInformationDescriptors mirrors the FreeBSD set;
// Hurd's ps supports a similar descriptor vocabulary.
func GetContainerPidInformationDescriptors() ([]string, error) {
	return []string{
		"args",
		"comm",
		"etime",
		"group",
		"nice",
		"pcpu",
		"pgid",
		"pid",
		"ppid",
		"rgroup",
		"ruser",
		"time",
		"tty",
		"user",
		"vsz",
	}, nil
}

func AddPrivilegedDevices(_ *generate.Generator, _ bool) error {
	return nil
}

// DeviceFromPath mirrors utils_linux.go using Hurd Stat_t.Rdev and
// the x/sys/unix Hurd Major/Minor helpers.
func DeviceFromPath(path string) (*spec.LinuxDevice, error) {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return nil, err
	}
	var devType string
	mode := stat.Mode
	m := os.FileMode(mode)
	switch {
	case mode&unix.S_IFBLK == unix.S_IFBLK:
		devType = "b"
	case mode&unix.S_IFCHR == unix.S_IFCHR:
		devType = "c"
	case mode&unix.S_IFIFO == unix.S_IFIFO:
		devType = "p"
	default:
		return nil, errors.New("not a device node")
	}
	uid := stat.Uid
	gid := stat.Gid
	return &spec.LinuxDevice{
		Type:     devType,
		Path:     path,
		FileMode: &m,
		UID:      &uid,
		GID:      &gid,
		Major:    int64(unix.Major(uint64(stat.Rdev))),
		Minor:    int64(unix.Minor(uint64(stat.Rdev))),
	}, nil
}
