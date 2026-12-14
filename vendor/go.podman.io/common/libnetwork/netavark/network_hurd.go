//go:build hurd

// Hurd stub of the netavark backend.
//
// Hurd has no network namespaces, netlink, or netavark binary;
// containers run with net=none semantics and runsc's netstack
// disabled (see podman stuff/hurd_plan.md §3.3). Setup therefore
// succeeds with no networks attached, and every operation that
// would create real networking fails loudly instead of silently
// succeeding with no network.
package netavark

import (
	"errors"

	"go.podman.io/common/libnetwork/types"
	"go.podman.io/common/pkg/config"
)

const defaultBridgeName = "podman"

const defaultRootLockPath = "/run/lock/netavark.lock"

var errHurdNetworkingUnsupported = errors.New("networking is not supported on hurd (net=none only)")

type InitConfig struct {
	NetworkConfigDir string
	NetavarkBinary   string
	AardvarkBinary   string
	NetworkRunDir    string
	Syslog           bool
	Config           *config.Config
}

// hurdNetwork implements types.ContainerNetwork with no-ops/errors.
type hurdNetwork struct{}

// NewNetworkInterface creates the Hurd stub ContainerNetwork.
func NewNetworkInterface(conf *InitConfig) (types.ContainerNetwork, error) {
	_ = conf
	return &hurdNetwork{}, nil
}

func (n *hurdNetwork) NetworkCreate(types.Network, *types.NetworkCreateOptions) (types.Network, error) {
	return types.Network{}, errHurdNetworkingUnsupported
}

func (n *hurdNetwork) NetworkUpdate(string, types.NetworkUpdateOptions) error {
	return errHurdNetworkingUnsupported
}

func (n *hurdNetwork) NetworkRemove(string) error {
	return errHurdNetworkingUnsupported
}

func (n *hurdNetwork) NetworkList(...types.FilterFunc) ([]types.Network, error) {
	return nil, nil
}

func (n *hurdNetwork) NetworkInspect(string) (types.Network, error) {
	return types.Network{}, errHurdNetworkingUnsupported
}

// Setup is a no-op success: the container gets no host network
// namespace because Hurd has none to give it. Callers must have
// already enforced net=none / no published ports.
func (n *hurdNetwork) Setup(string, types.SetupOptions) (map[string]types.StatusBlock, error) {
	return map[string]types.StatusBlock{}, nil
}

func (n *hurdNetwork) Teardown(string, types.TeardownOptions) error {
	return nil
}

func (n *hurdNetwork) RunInRootlessNetns(toRun func() error) error {
	return toRun()
}

func (n *hurdNetwork) RootlessNetnsInfo() (*types.RootlessNetnsInfo, error) {
	return nil, errHurdNetworkingUnsupported
}

func (n *hurdNetwork) PestoSocketPath() string {
	return ""
}

func (n *hurdNetwork) Drivers() []string {
	return []string{"bridge"}
}

func (n *hurdNetwork) DefaultNetworkName() string {
	return "podman"
}

func (n *hurdNetwork) NetworkInfo() types.NetworkInfo {
	return types.NetworkInfo{
		Backend:        types.Netavark,
		DefaultNetwork: "podman",
	}
}
