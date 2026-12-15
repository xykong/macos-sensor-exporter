//go:build darwin

package platform

/*
#include <stdlib.h>
#include <stdint.h>
#include <sys/sysctl.h>

static int mse_sysctl_int32(const char *name, int32_t *out) {
	size_t sz = sizeof(*out);
	return sysctlbyname(name, out, &sz, NULL, 0);
}
*/
import "C"

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/xykong/macos-sensor-exporter/internal/model"
)

var (
	infoOnce   sync.Once
	cachedInfo model.HardwareInfo
)

func sysctlString(key string) string {
	ckey := C.CString(key)
	defer C.free(unsafe.Pointer(ckey))

	var sz C.size_t
	if C.sysctlbyname(ckey, nil, &sz, nil, 0) != 0 || sz == 0 {
		return ""
	}
	buf := C.malloc(sz)
	if buf == nil {
		return ""
	}
	defer C.free(buf)

	if C.sysctlbyname(ckey, buf, &sz, nil, 0) != 0 {
		return ""
	}
	return C.GoString((*C.char)(buf))
}

func sysctlInt32(key string) (int, bool) {
	ckey := C.CString(key)
	defer C.free(unsafe.Pointer(ckey))

	var val C.int32_t
	if C.mse_sysctl_int32(ckey, &val) != 0 {
		return 0, false
	}
	return int(val), true
}

// Detect returns cached host hardware and OS topology via sysctl.
func Detect() model.HardwareInfo {
	infoOnce.Do(func() {
		hwModel := sysctlString("hw.model")
		chip := sysctlString("machdep.cpu.brand_string")
		osVer := sysctlString("kern.osproductversion")
		osBuild := sysctlString("kern.osversion")
		fam := DetectFamily(chip, runtime.GOARCH)

		var levels []model.PerfLevel
		if nLevels, ok := sysctlInt32("hw.nperflevels"); ok && nLevels > 0 && nLevels <= 16 {
			for i := range nLevels {
				name := sysctlString(fmt.Sprintf("hw.perflevel%d.name", i))
				phys, _ := sysctlInt32(fmt.Sprintf("hw.perflevel%d.physicalcpu", i))
				logi, _ := sysctlInt32(fmt.Sprintf("hw.perflevel%d.logicalcpu", i))
				if name == "" {
					name = fmt.Sprintf("level%d", i)
				}
				levels = append(levels, model.PerfLevel{
					Level:       i,
					Name:        name,
					PhysicalCPU: phys,
					LogicalCPU:  logi,
				})
			}
		} else {
			phys, _ := sysctlInt32("hw.physicalcpu")
			logi, _ := sysctlInt32("hw.logicalcpu")
			if phys > 0 || logi > 0 {
				levels = append(levels, model.PerfLevel{
					Level:       0,
					Name:        "Default",
					PhysicalCPU: phys,
					LogicalCPU:  logi,
				})
			}
		}

		cachedInfo = model.HardwareInfo{
			Model:      hwModel,
			Chip:       chip,
			Family:     string(fam),
			Arch:       runtime.GOARCH,
			OSVersion:  osVer,
			OSBuild:    osBuild,
			PerfLevels: levels,
		}
	})
	return cachedInfo
}
