//go:build hurd

package util //nolint:revive,nolintlint

/*
#cgo LDFLAGS: -lmachuser
#include <mach/mach_host.h>
#include <mach/mach_traps.h>
#include <mach/time_value.h>
#include <stddef.h>

static int hurd_uptime_seconds(long long *sec_out, long long *nsec_out) {
	time_value64_t tv;
	kern_return_t kr = host_get_uptime64(mach_host_self(), &tv);
	if (kr != 0) return (int)kr;
	*sec_out = (long long)tv.seconds;
	*nsec_out = (long long)tv.nanoseconds;
	return 0;
}
*/
import "C"

import (
	"fmt"
	"time"
)

// ReadUptime returns host uptime via Mach host_get_uptime64.
func ReadUptime() (time.Duration, error) {
	var sec, nsec C.longlong
	if rc := C.hurd_uptime_seconds(&sec, &nsec); rc != 0 {
		return 0, fmt.Errorf("mach host_get_uptime64 failed: %d", int(rc))
	}
	return time.Duration(int64(sec))*time.Second + time.Duration(int64(nsec)), nil
}
