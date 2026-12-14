//go:build hurd

package provider

import (
	"fmt"

	"go.podman.io/podman/v6/pkg/machine/define"
	"go.podman.io/podman/v6/pkg/machine/vmconfigs"
)

// Hurd has no supported VM provider yet (QEMU machine support is
// linux/freebsd/windows only). Return errors rather than pulling
// the whole qemu package into a GOOS=hurd build.
func Get() (vmconfigs.VMProvider, error) {
	return nil, fmt.Errorf("podman machine is not supported on hurd")
}

func GetAll() []vmconfigs.VMProvider {
	return nil
}

func GetByVMType(resolvedVMType define.VMType) (vmconfigs.VMProvider, error) {
	return nil, fmt.Errorf("unsupported virtualization provider: `%s`", resolvedVMType.String())
}

func IsInstalled(provider define.VMType) (bool, error) {
	return false, nil
}

func HasPermsForProvider(provider define.VMType) bool {
	return false
}
