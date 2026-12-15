#include "gpu_darwin.h"

#include <string.h>
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>

static int mse_dict_get_double(CFDictionaryRef dict, CFStringRef key, double *out) {
    if (dict == NULL || key == NULL || out == NULL) {
        return 0;
    }
    CFTypeRef val = CFDictionaryGetValue(dict, key);
    if (val == NULL || CFGetTypeID(val) != CFNumberGetTypeID()) {
        return 0;
    }
    return CFNumberGetValue((CFNumberRef)val, kCFNumberDoubleType, out) ? 1 : 0;
}

static int mse_dict_get_u64(CFDictionaryRef dict, CFStringRef key, uint64_t *out) {
    if (dict == NULL || key == NULL || out == NULL) {
        return 0;
    }
    CFTypeRef val = CFDictionaryGetValue(dict, key);
    if (val == NULL || CFGetTypeID(val) != CFNumberGetTypeID()) {
        return 0;
    }
    int64_t signed_val = 0;
    if (!CFNumberGetValue((CFNumberRef)val, kCFNumberSInt64Type, &signed_val) || signed_val < 0) {
        return 0;
    }
    *out = (uint64_t)signed_val;
    return 1;
}

int mse_gpu_collect(mse_gpu_entry_t out[MSE_MAX_GPUS]) {
    if (out == NULL) {
        return 0;
    }

    CFMutableDictionaryRef match = IOServiceMatching("IOAccelerator");
    if (match == NULL) {
        return 0;
    }

    io_iterator_t iter = IO_OBJECT_NULL;
    if (IOServiceGetMatchingServices(kIOMainPortDefault, match, &iter) != KERN_SUCCESS) {
        return 0;
    }

    int count = 0;
    io_service_t svc = IO_OBJECT_NULL;
    while ((svc = IOIteratorNext(iter)) != IO_OBJECT_NULL && count < MSE_MAX_GPUS) {
        CFMutableDictionaryRef props = NULL;
        if (IORegistryEntryCreateCFProperties(svc, &props, kCFAllocatorDefault, 0) == KERN_SUCCESS && props != NULL) {
            CFTypeRef stats_ref = CFDictionaryGetValue(props, CFSTR("PerformanceStatistics"));
            if (stats_ref != NULL && CFGetTypeID(stats_ref) == CFDictionaryGetTypeID()) {
                CFDictionaryRef stats = (CFDictionaryRef)stats_ref;
                mse_gpu_entry_t *e = &out[count];
                memset(e, 0, sizeof(*e));

                CFTypeRef model_ref = CFDictionaryGetValue(props, CFSTR("model"));
                if (model_ref != NULL && CFGetTypeID(model_ref) == CFStringGetTypeID()) {
                    CFStringGetCString((CFStringRef)model_ref, e->model, sizeof(e->model), kCFStringEncodingUTF8);
                }
                if (e->model[0] == '\0') {
                    snprintf(e->model, sizeof(e->model), "gpu_%d", count);
                }

                e->has_device_util    = mse_dict_get_double(stats, CFSTR("Device Utilization %"), &e->device_util_pct);
                e->has_renderer_util  = mse_dict_get_double(stats, CFSTR("Renderer Utilization %"), &e->renderer_util_pct);
                e->has_tiler_util     = mse_dict_get_double(stats, CFSTR("Tiler Utilization %"), &e->tiler_util_pct);
                e->has_alloc_mem      = mse_dict_get_double(stats, CFSTR("Alloc system memory"), &e->alloc_mem_bytes);
                e->has_in_use_mem     = mse_dict_get_double(stats, CFSTR("In use system memory"), &e->in_use_mem_bytes);
                e->has_recovery_count = mse_dict_get_u64(stats, CFSTR("recoveryCount"), &e->recovery_count);

                count++;
            }
            CFRelease(props);
        }
        IOObjectRelease(svc);
    }

    IOObjectRelease(iter);
    return count;
}
