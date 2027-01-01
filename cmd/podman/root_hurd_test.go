//go:build hurd && !remote

package main

import (
	"os"
	"os/exec"
	"syscall"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestHurdRootlessRejectedBeforeEngineInit(t *testing.T) {
	const helperEnv = "PODMAN_TEST_HURD_ROOTLESS_HELPER"
	if os.Getenv(helperEnv) == "1" || os.Geteuid() != 0 {
		err := persistentPreRunE(&cobra.Command{Use: "version"}, nil)
		require.EqualError(t, err, "rootless mode is not supported on Hurd - run podman as root")
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestHurdRootlessRejectedBeforeEngineInit$")
	cmd.Dir = os.TempDir()
	cmd.Env = append(os.Environ(), helperEnv+"=1", "HOME="+os.TempDir(), "XDG_CONFIG_HOME="+os.TempDir())
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
}
