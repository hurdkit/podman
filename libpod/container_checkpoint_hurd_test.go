//go:build hurd && !remote

package libpod

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHurdCheckpointRestoreUnsupported(t *testing.T) {
	ctr := &Container{}
	_, _, err := ctr.Checkpoint(context.Background(), ContainerCheckpointOptions{})
	require.ErrorContains(t, err, "checkpointing is not supported on Hurd")
	_, _, err = ctr.Restore(context.Background(), ContainerCheckpointOptions{})
	require.ErrorContains(t, err, "restoring containers is not supported on Hurd")
}
