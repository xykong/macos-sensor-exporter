//go:build darwin

package selfobs

/*
#include <stdint.h>
#include <mach/mach.h>
#include <mach/mach_port.h>
#include <mach/task_info.h>

static int mse_read_self_stats(uint64_t *port_count, uint64_t *rss_bytes) {
	mach_port_name_array_t names = NULL;
	mach_msg_type_number_t name_count = 0;
	mach_port_type_array_t types = NULL;
	mach_msg_type_number_t type_count = 0;

	kern_return_t kr = mach_port_names(mach_task_self(), &names, &name_count, &types, &type_count);
	if (kr != KERN_SUCCESS) {
		return -1;
	}
	*port_count = (uint64_t)name_count;
	if (names != NULL && name_count > 0) {
		vm_deallocate(mach_task_self(), (vm_address_t)names, name_count * sizeof(mach_port_name_t));
	}
	if (types != NULL && type_count > 0) {
		vm_deallocate(mach_task_self(), (vm_address_t)types, type_count * sizeof(mach_port_type_t));
	}

	struct mach_task_basic_info info;
	mach_msg_type_number_t info_count = MACH_TASK_BASIC_INFO_COUNT;
	kr = task_info(mach_task_self(), MACH_TASK_BASIC_INFO, (task_info_t)&info, &info_count);
	if (kr != KERN_SUCCESS) {
		return -2;
	}
	*rss_bytes = (uint64_t)info.resident_size;
	return 0;
}
*/
import "C"

import (
	"context"
	"fmt"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

// Collector inspects the exporter's own Mach port count and resident memory.
type Collector struct{}

func NewCollector() *Collector { return &Collector{} }

func (c *Collector) Name() string         { return "self" }
func (c *Collector) DefaultEnabled() bool { return true }

func (c *Collector) Collect(_ context.Context, snap *model.Snapshot) (uint64, error) {
	var ports, rss C.uint64_t
	if rc := C.mse_read_self_stats(&ports, &rss); rc != 0 {
		return 0, fmt.Errorf("failed to read self task stats (rc=%d)", int(rc))
	}
	snap.Self = model.SelfStats{
		Available:           true,
		MachPortCount:       uint64(ports),
		ResidentMemoryBytes: uint64(rss),
	}
	return 0, nil
}
