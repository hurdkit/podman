//go:build !remote && (linux || freebsd)

package libpod

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// openControlFile opens the terminal control FIFO libpod writes
// resize requests to. The Hurd variant (oci_conmon_attach_hurd.go)
// dials a socket instead because Hurd rejects plain-file opens of
// socket nodes.
func openControlFile(ctr *Container, parentDir string) (*os.File, error) {
	return openControlFilePath(ctr, filepath.Join(parentDir, "ctl"))
}

// openControlFilePath opens the ctl FIFO at an explicit path. The
// interactive CLI resize path (registerResizeFunc) writes through
// the same gate as the API resize path instead of open(2)ing the
// path directly, so conmon's ctl transport is defined in exactly
// one place per platform.
func openControlFilePath(ctr *Container, controlPath string) (*os.File, error) {
	for range 600 {
		controlFile, err := os.OpenFile(controlPath, unix.O_WRONLY|unix.O_NONBLOCK, 0)
		if err == nil {
			return controlFile, nil
		}
		if !isRetryable(err) {
			return nil, fmt.Errorf("could not open ctl file for terminal resize for container %s: %w", ctr.ID(), err)
		}
		time.Sleep(time.Second / 10)
	}
	return nil, fmt.Errorf("timeout waiting for %q", controlPath)
}
