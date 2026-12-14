//go:build hurd

package util //nolint:revive,nolintlint

import "golang.org/x/sys/unix"

// Hurd's Utsname.Release is [1024]int8 (signed), unlike Linux's
// uint8, so scan manually instead of bytes.IndexByte.
func ReadKernelVersion() (string, error) {
	var uname unix.Utsname
	if err := unix.Uname(&uname); err != nil {
		return "", err
	}
	for i, c := range uname.Release {
		if c == 0 {
			b := make([]byte, i)
			for j := 0; j < i; j++ {
				b[j] = byte(uname.Release[j])
			}
			return string(b), nil
		}
	}
	return "", nil
}
