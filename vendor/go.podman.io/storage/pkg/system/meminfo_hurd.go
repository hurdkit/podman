//go:build hurd

package system

/*
#cgo LDFLAGS: -lmachuser
#include <mach/host_info.h>
#include <mach/mach_host.h>
#include <mach/mach_traps.h>
#include <mach/vm_statistics.h>
#include <mach.h>
#include <stddef.h>

static int hurd_read_meminfo(long long *total_out, long long *free_out, long long *avail_out) {
	struct host_basic_info basic;
	mach_msg_type_number_t count = HOST_BASIC_INFO_COUNT;
	kern_return_t kr = host_info(mach_host_self(), HOST_BASIC_INFO, (host_info_t)&basic, &count);
	if (kr != KERN_SUCCESS) return (int)kr;
	vm_statistics_data_t vm;
	kr = vm_statistics(mach_task_self(), &vm);
	if (kr != KERN_SUCCESS) return (int)kr;
	if (vm.pagesize <= 0) return -1;
	*total_out = (long long)basic.memory_size;
	*free_out = (long long)vm.free_count * (long long)vm.pagesize +
		(long long)vm.inactive_count * (long long)vm.pagesize;
	*avail_out = *free_out + (long long)vm.active_count * (long long)vm.pagesize / 4;
	return 0;
}
*/
import "C"

import "fmt"

// ReadMemInfo returns host memory statistics via Mach
// host_basic_info (total RAM) and vm_statistics (free pages).
// No /proc/meminfo exists on Hurd. MemAvailable is estimated as
// free+inactive+quarter-active (Mach has no Linux-style
// available estimate); -1 would also be honest, but callers
// (podman info) display the estimate directly, and kernel
// free+inactive is the standard available approximation.
func ReadMemInfo() (*MemInfo, error) {
	var total, freeB, availB C.longlong
	if rc := C.hurd_read_meminfo(&total, &freeB, &availB); rc != 0 {
		return nil, fmt.Errorf("mach host_info/vm_statistics failed: %d", int(rc))
	}
	return &MemInfo{
		MemTotal:     int64(total),
		MemFree:      int64(freeB),
		MemAvailable: int64(availB),
		SwapTotal:    0,
		SwapFree:     0,
	}, nil
}
