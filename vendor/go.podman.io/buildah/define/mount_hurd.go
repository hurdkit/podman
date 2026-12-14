//go:build hurd

package define

const (
	// TypeBind is the type for mounting host dir. Hurd has no
	// mount(2); the string is retained for OCI spec compatibility
	// with runsc/gofer (see podman stuff/hurd_plan.md §3.1).
	TypeBind = "bind"

	// TempDir is the default for storing temporary files
	TempDir = "/tmp"
)

// Mount potions for bind
var BindOptions = []string{}
