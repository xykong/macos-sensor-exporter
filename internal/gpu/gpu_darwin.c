#include "gpu_darwin.h"

#include <stdio.h>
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

static void mse_copy_cfstring_trunc(CFStringRef str, char *buf, size_t buf_len) {
    if (buf == NULL || buf_len == 0) {
        return;
    }
    buf[0] = '\0';
    if (str == NULL) {
        return;
    }
    if (!CFStringGetCString(str, buf, (CFIndex)buf_len, kCFStringEncodingUTF8)) {
        CFIndex used = 0;
        CFRange range = CFRangeMake(0, CFStringGetLength(str));
        CFStringGetBytes(str, range, kCFStringEncodingUTF8, '?', false, (UInt8 *)buf, (CFIndex)(buf_len - 1), &used);
        if (used >= 0 && (size_t)used < buf_len) {
            buf[used] = '\0';
        } else {
            buf[buf_len - 1] = '\0';
        }
    }
}

typedef struct {
    void *ctx;
    int (*next)(void *ctx, uintptr_t *out_handle);
    int (*read)(void *ctx, uintptr_t handle, mse_gpu_entry_t *out_entry);
    void (*release)(void *ctx, uintptr_t handle);
} mse_gpu_enum_ops_t;

static int mse_gpu_collect_loop(const mse_gpu_enum_ops_t *ops, mse_gpu_entry_t out[MSE_MAX_GPUS], int *out_truncated) {
    if (out_truncated != NULL) {
        *out_truncated = 0;
    }
    if (ops == NULL || out == NULL) {
        return 0;
    }
    int count = 0;
    uintptr_t handle = 0;
    /* Always release every service returned by next(), including when capacity is full. */
    while (ops->next(ops->ctx, &handle)) {
        mse_gpu_entry_t item;
        memset(&item, 0, sizeof(item));
        if (ops->read(ops->ctx, handle, &item)) {
            if (count >= MSE_MAX_GPUS) {
                if (out_truncated != NULL) {
                    *out_truncated = 1;
                }
                ops->release(ops->ctx, handle);
                break;
            }
            out[count++] = item;
        }
        ops->release(ops->ctx, handle);
    }
    return count;
}

static int mse_gpu_iokit_next(void *ctx, uintptr_t *out_handle) {
    io_iterator_t *iter = (io_iterator_t *)ctx;
    io_service_t svc = IOIteratorNext(*iter);
    if (svc == IO_OBJECT_NULL) {
        return 0;
    }
    *out_handle = (uintptr_t)svc;
    return 1;
}

static int mse_gpu_iokit_read(void *ctx, uintptr_t handle, mse_gpu_entry_t *e) {
    (void)ctx;
    io_service_t svc = (io_service_t)handle;
    CFMutableDictionaryRef props = NULL;
    if (IORegistryEntryCreateCFProperties(svc, &props, kCFAllocatorDefault, 0) != KERN_SUCCESS || props == NULL) {
        return 0;
    }
    int accepted = 0;
    CFTypeRef stats_ref = CFDictionaryGetValue(props, CFSTR("PerformanceStatistics"));
    if (stats_ref != NULL && CFGetTypeID(stats_ref) == CFDictionaryGetTypeID()) {
        CFDictionaryRef stats = (CFDictionaryRef)stats_ref;
        uint64_t reg_id = 0;
        if (IORegistryEntryGetRegistryEntryID(svc, &reg_id) == KERN_SUCCESS) {
            e->registry_id = reg_id;
        }

        CFTypeRef model_ref = CFDictionaryGetValue(props, CFSTR("model"));
        if (model_ref != NULL && CFGetTypeID(model_ref) == CFStringGetTypeID()) {
            mse_copy_cfstring_trunc((CFStringRef)model_ref, e->model, sizeof(e->model));
        }
        /* Intel/AMD discrete GPUs store model as CFData on the parent IOPCIDevice or expose IOClass. */
        if (e->model[0] == '\0') {
            io_registry_entry_t parent = IO_OBJECT_NULL;
            if (IORegistryEntryGetParentEntry(svc, kIOServicePlane, &parent) == KERN_SUCCESS && parent != IO_OBJECT_NULL) {
                CFTypeRef pmodel = IORegistryEntryCreateCFProperty(parent, CFSTR("model"), kCFAllocatorDefault, 0);
                if (pmodel != NULL) {
                    if (CFGetTypeID(pmodel) == CFStringGetTypeID()) {
                        mse_copy_cfstring_trunc((CFStringRef)pmodel, e->model, sizeof(e->model));
                    } else if (CFGetTypeID(pmodel) == CFDataGetTypeID()) {
                        CFIndex dlen = CFDataGetLength((CFDataRef)pmodel);
                        if (dlen > 0) {
                            size_t copy_len = (size_t)dlen < sizeof(e->model) - 1 ? (size_t)dlen : sizeof(e->model) - 1;
                            memcpy(e->model, CFDataGetBytePtr((CFDataRef)pmodel), copy_len);
                            e->model[copy_len] = '\0';
                        }
                    }
                    CFRelease(pmodel);
                }
                IOObjectRelease(parent);
            }
        }
        if (e->model[0] == '\0') {
            CFTypeRef cls_ref = CFDictionaryGetValue(props, CFSTR("IOClass"));
            if (cls_ref != NULL && CFGetTypeID(cls_ref) == CFStringGetTypeID()) {
                mse_copy_cfstring_trunc((CFStringRef)cls_ref, e->model, sizeof(e->model));
            }
        }
        if (e->model[0] == '\0') {
            snprintf(e->model, sizeof(e->model), "gpu_%llx", (unsigned long long)e->registry_id);
        }

        e->has_device_util    = mse_dict_get_double(stats, CFSTR("Device Utilization %"), &e->device_util_pct);
        e->has_renderer_util  = mse_dict_get_double(stats, CFSTR("Renderer Utilization %"), &e->renderer_util_pct);
        e->has_tiler_util     = mse_dict_get_double(stats, CFSTR("Tiler Utilization %"), &e->tiler_util_pct);
        e->has_alloc_mem      = mse_dict_get_double(stats, CFSTR("Alloc system memory"), &e->alloc_mem_bytes);
        e->has_in_use_mem     = mse_dict_get_double(stats, CFSTR("In use system memory"), &e->in_use_mem_bytes);
        e->has_recovery_count = mse_dict_get_u64(stats, CFSTR("recoveryCount"), &e->recovery_count);
        accepted = 1;
    }
    CFRelease(props);
    return accepted;
}

static void mse_gpu_iokit_release(void *ctx, uintptr_t handle) {
    (void)ctx;
    IOObjectRelease((io_service_t)handle);
}

int mse_gpu_collect(mse_gpu_entry_t out[MSE_MAX_GPUS], int *out_truncated) {
    if (out_truncated != NULL) {
        *out_truncated = 0;
    }
    if (out == NULL) {
        return -1;
    }

    CFMutableDictionaryRef match = IOServiceMatching("IOAccelerator");
    if (match == NULL) {
        return -1;
    }

    io_iterator_t iter = IO_OBJECT_NULL;
    if (IOServiceGetMatchingServices(kIOMainPortDefault, match, &iter) != KERN_SUCCESS) {
        return -1;
    }

    mse_gpu_enum_ops_t ops = {
        .ctx = &iter,
        .next = mse_gpu_iokit_next,
        .read = mse_gpu_iokit_read,
        .release = mse_gpu_iokit_release,
    };
    int count = mse_gpu_collect_loop(&ops, out, out_truncated);
    IOObjectRelease(iter);
    return count;
}

typedef struct {
    int total;
    int acquired;
    int released;
} mse_gpu_mock_ctx_t;

static int mse_gpu_mock_next(void *ctx, uintptr_t *out_handle) {
    mse_gpu_mock_ctx_t *m = (mse_gpu_mock_ctx_t *)ctx;
    if (m->acquired >= m->total) {
        return 0;
    }
    m->acquired++;
    *out_handle = (uintptr_t)m->acquired;
    return 1;
}

static int mse_gpu_mock_read(void *ctx, uintptr_t handle, mse_gpu_entry_t *out_entry) {
    (void)ctx;
    out_entry->registry_id = (uint64_t)handle;
    snprintf(out_entry->model, sizeof(out_entry->model), "mock_gpu_%llu", (unsigned long long)handle);
    return 1;
}

static void mse_gpu_mock_release(void *ctx, uintptr_t handle) {
    (void)handle;
    mse_gpu_mock_ctx_t *m = (mse_gpu_mock_ctx_t *)ctx;
    m->released++;
}

int mse_gpu_selftest_bounded_enum(int total_services, int *out_acquired, int *out_released, int *out_truncated) {
    mse_gpu_mock_ctx_t m = {.total = total_services, .acquired = 0, .released = 0};
    mse_gpu_enum_ops_t ops = {
        .ctx = &m,
        .next = mse_gpu_mock_next,
        .read = mse_gpu_mock_read,
        .release = mse_gpu_mock_release,
    };
    mse_gpu_entry_t buf[MSE_MAX_GPUS];
    int accepted = mse_gpu_collect_loop(&ops, buf, out_truncated);
    if (out_acquired != NULL) *out_acquired = m.acquired;
    if (out_released != NULL) *out_released = m.released;
    return accepted;
}
