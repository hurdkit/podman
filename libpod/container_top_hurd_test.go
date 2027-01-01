//go:build hurd && !remote

package libpod

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHurdTopUnsupported(t *testing.T) {
	output, err := (&Container{}).Top(nil)
	require.Nil(t, output)
	require.EqualError(t, err, "podman top is not supported on hurd")
}
