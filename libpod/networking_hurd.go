//go:build !remote

package libpod

import (
	"errors"
	"fmt"

	"go.podman.io/common/libnetwork/types"
	"go.podman.io/podman/v6/libpod/define"
)

// Hurd networking v1: net=none only (see stuff/hurd_plan.md §3.3).
// There are no network namespaces, netlink, or netavark on Hurd;
// runsc runs with its netstack disabled. These are no-ops that
// succeed only when no networking was requested; anything that
// would need host networking fails loudly.

func (r *Runtime) setupNetNS(_ *Container) error {
	return nil
}

func (r *Runtime) configureNetNS(ctr *Container, _ string, _ bool) (status map[string]types.StatusBlock, rerr error) {
	if len(ctr.config.PortMappings) > 0 {
		return nil, fmt.Errorf("port mappings are not supported on hurd (net=none only)")
	}
	networks, err := ctr.networks()
	if err != nil {
		return nil, err
	}
	if len(networks) == 0 {
		return nil, nil
	}
	return nil, fmt.Errorf("container networking is not supported on hurd (net=none only)")
}

func (r *Runtime) createNetNS(ctr *Container) (n string, q map[string]types.StatusBlock, retErr error) {
	status, err := r.configureNetNS(ctr, "", false)
	if err != nil {
		return "", nil, err
	}
	// No namespace exists on Hurd; empty NetNS path signals
	// net=none to callers (prepare() only records it when set).
	return "", status, nil
}

func (r *Runtime) teardownNetNS(_ *Container) error {
	return nil
}

func getContainerNetIO(_ *Container) (map[string]define.ContainerNetworkStats, error) {
	return nil, nil
}

func (c *Container) joinedNetworkNSPath() (string, bool) {
	return c.state.NetNS, false
}

func (c *Container) inspectJoinedNetworkNS(_ string) (q types.StatusBlock, retErr error) {
	return types.StatusBlock{}, nil
}

func (c *Container) reloadRootlessRLKPortMapping() error {
	return errors.New("unsupported (*Container).reloadRootlessRLKPortMapping")
}
