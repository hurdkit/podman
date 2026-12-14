//go:build hurd

package network

// Hurd networking is net=none only in v1 (no netns/netavark);
// these paths exist only so config defaults resolve. Mirror Linux.
const isHurdNetNoneStub = true

const (
	netavarkConfigDir = "/etc/containers/networks"
	netavarkRunDir    = "/run/containers/networks"
)
