//go:build hurd

package define

// Hurd has no mount(2); filesystem composition is via translators.
// TypeBind is retained as the OCI spec "type" string runsc/gofer
// interprets for host-directory mounts; libpod never calls
// mount(2) itself on Hurd (see container_internal_hurd.go).
const (
	// TypeBind is the type for mounting host dir
	TypeBind = "bind"
)

// Mount potions for bind
var BindOptions = []string{TypeBind}
