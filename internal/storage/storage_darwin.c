#include "storage_darwin.h"

#include <stdio.h>
#include <string.h>
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/IOCFPlugIn.h>
#include <IOKit/storage/nvme/NVMeSMARTLibExternal.h>

static int mse_sdict_u64(CFDictionaryRef d, CFStringRef k, uint64_t *out) {
    if (d == NULL || k == NULL || out == NULL) {
        return 0;
    }
    CFTypeRef v = CFDictionaryGetValue(d, k);
    if (v == NULL || CFGetTypeID(v) != CFNumberGetTypeID()) {
        return 0;
    }
    int64_t sv = 0;
    if (!CFNumberGetValue((CFNumberRef)v, kCFNumberSInt64Type, &sv) || sv < 0) {
        return 0;
    }
    *out = (uint64_t)sv;
    return 1;
}

static void mse_storage_copy_cfstr(CFStringRef str, char *buf, size_t buf_len) {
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

double mse_storage_u128_to_double(uint64_t lo, uint64_t hi) {
    return (double)lo + (double)hi * 18446744073709551616.0;
}

int mse_storage_kelvin_to_celsius(uint16_t kelvin, double *out_celsius) {
    if (out_celsius == NULL || kelvin < 223 || kelvin > 423) {
        return 0;
    }
    *out_celsius = (double)kelvin - 273.15;
    return 1;
}

/* Decode NVMe 128-bit little-endian counter represented as uint64_t[2]. */
static double mse_u128_to_double(const uint64_t limbs[2]) {
    return mse_storage_u128_to_double(limbs[0], limbs[1]);
}

static void mse_find_bsd_name(io_registry_entry_t root, char out[64]) {
    out[0] = '\0';
    io_iterator_t iter = IO_OBJECT_NULL;
    if (IORegistryEntryCreateIterator(root, kIOServicePlane, kIORegistryIterateRecursively, &iter) != KERN_SUCCESS) {
        return;
    }
    io_registry_entry_t entry = IO_OBJECT_NULL;
    while ((entry = IOIteratorNext(iter)) != IO_OBJECT_NULL) {
        if (IOObjectConformsTo(entry, "IOMedia")) {
            CFTypeRef whole = IORegistryEntryCreateCFProperty(entry, CFSTR("Whole"), kCFAllocatorDefault, 0);
            int is_whole = (whole != NULL && CFGetTypeID(whole) == CFBooleanGetTypeID() && CFBooleanGetValue((CFBooleanRef)whole));
            if (whole != NULL) {
                CFRelease(whole);
            }
            if (is_whole) {
                CFTypeRef bsd = IORegistryEntryCreateCFProperty(entry, CFSTR("BSD Name"), kCFAllocatorDefault, 0);
                if (bsd != NULL) {
                    if (CFGetTypeID(bsd) == CFStringGetTypeID()) {
                        mse_storage_copy_cfstr((CFStringRef)bsd, out, 64);
                    }
                    CFRelease(bsd);
                }
                IOObjectRelease(entry);
                break;
            }
        }
        IOObjectRelease(entry);
    }
    IOObjectRelease(iter);
}

static void mse_read_driver_stats(io_registry_entry_t dev, mse_storage_device_t *out) {
    io_iterator_t iter = IO_OBJECT_NULL;
    if (IORegistryEntryGetChildIterator(dev, kIOServicePlane, &iter) != KERN_SUCCESS) {
        return;
    }
    io_registry_entry_t child = IO_OBJECT_NULL;
    while ((child = IOIteratorNext(iter)) != IO_OBJECT_NULL) {
        if (IOObjectConformsTo(child, "IOBlockStorageDriver")) {
            CFTypeRef stats_ref = IORegistryEntryCreateCFProperty(child, CFSTR("Statistics"), kCFAllocatorDefault, 0);
            if (stats_ref != NULL) {
                if (CFGetTypeID(stats_ref) == CFDictionaryGetTypeID()) {
                    CFDictionaryRef st = (CFDictionaryRef)stats_ref;
                    out->has_bytes_read      = mse_sdict_u64(st, CFSTR("Bytes (Read)"), &out->bytes_read);
                    out->has_bytes_written   = mse_sdict_u64(st, CFSTR("Bytes (Write)"), &out->bytes_written);
                    out->has_ops_read        = mse_sdict_u64(st, CFSTR("Operations (Read)"), &out->ops_read);
                    out->has_ops_written     = mse_sdict_u64(st, CFSTR("Operations (Write)"), &out->ops_written);
                    out->has_errors_read     = mse_sdict_u64(st, CFSTR("Errors (Read)"), &out->errors_read);
                    out->has_errors_written  = mse_sdict_u64(st, CFSTR("Errors (Write)"), &out->errors_written);
                    out->has_retries_read    = mse_sdict_u64(st, CFSTR("Retries (Read)"), &out->retries_read);
                    out->has_retries_written = mse_sdict_u64(st, CFSTR("Retries (Write)"), &out->retries_written);
                    out->has_io_stats = out->has_bytes_read || out->has_bytes_written ||
                                        out->has_ops_read || out->has_ops_written ||
                                        out->has_errors_read || out->has_errors_written ||
                                        out->has_retries_read || out->has_retries_written;
                }
                CFRelease(stats_ref);
            }
            IOObjectRelease(child);
            break;
        }
        IOObjectRelease(child);
    }
    IOObjectRelease(iter);
}

static void mse_read_nvme_smart(io_service_t svc, mse_storage_device_t *out) {
    CFTypeRef cap = IORegistryEntryCreateCFProperty(svc, CFSTR("NVMe SMART Capable"), kCFAllocatorDefault, 0);
    int capable = (cap != NULL && CFGetTypeID(cap) == CFBooleanGetTypeID() && CFBooleanGetValue((CFBooleanRef)cap));
    if (cap != NULL) {
        CFRelease(cap);
    }
    if (!capable) {
        return;
    }

    IOCFPlugInInterface **plug = NULL;
    SInt32 score = 0;
    kern_return_t kr = IOCreatePlugInInterfaceForService(svc, kIONVMeSMARTUserClientTypeID, kIOCFPlugInInterfaceID, &plug, &score);
    if (kr != KERN_SUCCESS || plug == NULL) {
        return;
    }

    IONVMeSMARTInterface **smart = NULL;
    HRESULT hr = (*plug)->QueryInterface(plug, CFUUIDGetUUIDBytes(kIONVMeSMARTInterfaceID), (LPVOID *)&smart);
    if (hr == S_OK && smart != NULL) {
        NVMeSMARTData data;
        memset(&data, 0, sizeof(data));
        if ((*smart)->SMARTReadData(smart, &data) == kIOReturnSuccess) {
            out->has_smart          = 1;
            /* Reject 0 K / out-of-range composite temperature so unavailable values never emit -273.15 C. */
            if (mse_storage_kelvin_to_celsius(data.TEMPERATURE, &out->temp_celsius)) {
                out->has_smart_temp = 1;
            }
            out->avail_spare_ratio   = (double)data.AVAILABLE_SPARE / 100.0;
            out->spare_thresh_ratio  = (double)data.AVAILABLE_SPARE_THRESHOLD / 100.0;
            out->pct_used_ratio      = (double)data.PERCENTAGE_USED / 100.0;
            out->critical_warning    = data.CRITICAL_WARNING;
            out->media_errors        = mse_u128_to_double(data.MEDIA_ERRORS);
            /* NVMe spec: Data Units are reported in units of 1000 x 512 bytes = 512,000 bytes. */
            out->smart_bytes_written = mse_u128_to_double(data.DATA_UNITS_WRITTEN) * 512000.0;
            out->smart_bytes_read    = mse_u128_to_double(data.DATA_UNITS_READ) * 512000.0;
            out->power_on_hours      = mse_u128_to_double(data.POWER_ON_HOURS);
            out->unsafe_shutdowns    = mse_u128_to_double(data.UNSAFE_SHUTDOWNS);
        }
        (*smart)->Release(smart);
    }
    IODestroyPlugInInterface(plug);
}

typedef struct {
    void *ctx;
    int (*next)(void *ctx, uintptr_t *out_handle);
    int (*read)(void *ctx, uintptr_t handle, mse_storage_device_t *out_item);
    void (*release)(void *ctx, uintptr_t handle);
} mse_storage_enum_ops_t;

static int mse_storage_collect_loop(const mse_storage_enum_ops_t *ops, mse_storage_device_t out[MSE_MAX_STORAGE_DEVICES], int *out_truncated) {
    if (out_truncated != NULL) {
        *out_truncated = 0;
    }
    if (ops == NULL || out == NULL) {
        return 0;
    }
    int count = 0;
    uintptr_t handle = 0;
    /* Always release every service returned by next(), including at capacity limit. */
    while (ops->next(ops->ctx, &handle)) {
        mse_storage_device_t item;
        memset(&item, 0, sizeof(item));
        if (ops->read(ops->ctx, handle, &item)) {
            if (count >= MSE_MAX_STORAGE_DEVICES) {
                if (out_truncated != NULL) {
                    *out_truncated = 1;
                }
                ops->release(ops->ctx, handle);
                break;
            }
            if (item.device[0] == '\0') {
                snprintf(item.device, sizeof(item.device), "reg_%llx", (unsigned long long)item.registry_id);
            }
            if (item.model[0] == '\0') {
                snprintf(item.model, sizeof(item.model), "unknown");
            }
            out[count++] = item;
        }
        ops->release(ops->ctx, handle);
    }
    return count;
}

static int mse_storage_iokit_next(void *ctx, uintptr_t *out_handle) {
    io_iterator_t *iter = (io_iterator_t *)ctx;
    io_service_t svc = IOIteratorNext(*iter);
    if (svc == IO_OBJECT_NULL) {
        return 0;
    }
    *out_handle = (uintptr_t)svc;
    return 1;
}

static int mse_storage_iokit_read(void *ctx, uintptr_t handle, mse_storage_device_t *item) {
    (void)ctx;
    io_service_t svc = (io_service_t)handle;

    uint64_t reg_id = 0;
    if (IORegistryEntryGetRegistryEntryID(svc, &reg_id) == KERN_SUCCESS) {
        item->registry_id = reg_id;
    }

    CFTypeRef dchars = IORegistryEntryCreateCFProperty(svc, CFSTR("Device Characteristics"), kCFAllocatorDefault, 0);
    if (dchars != NULL) {
        if (CFGetTypeID(dchars) == CFDictionaryGetTypeID()) {
            CFTypeRef pname = CFDictionaryGetValue((CFDictionaryRef)dchars, CFSTR("Product Name"));
            if (pname != NULL && CFGetTypeID(pname) == CFStringGetTypeID()) {
                mse_storage_copy_cfstr((CFStringRef)pname, item->model, sizeof(item->model));
            }
        }
        CFRelease(dchars);
    }

    mse_find_bsd_name(svc, item->device);
    mse_read_driver_stats(svc, item);
    mse_read_nvme_smart(svc, item);
    return item->has_io_stats || item->has_smart;
}

static void mse_storage_iokit_release(void *ctx, uintptr_t handle) {
    (void)ctx;
    IOObjectRelease((io_service_t)handle);
}

int mse_storage_collect(mse_storage_device_t out[MSE_MAX_STORAGE_DEVICES], int *out_truncated) {
    if (out_truncated != NULL) {
        *out_truncated = 0;
    }
    if (out == NULL) {
        return -1;
    }

    CFMutableDictionaryRef match = IOServiceMatching("IOBlockStorageDevice");
    if (match == NULL) {
        return -1;
    }

    io_iterator_t iter = IO_OBJECT_NULL;
    if (IOServiceGetMatchingServices(kIOMainPortDefault, match, &iter) != KERN_SUCCESS) {
        return -1;
    }

    mse_storage_enum_ops_t ops = {
        .ctx = &iter,
        .next = mse_storage_iokit_next,
        .read = mse_storage_iokit_read,
        .release = mse_storage_iokit_release,
    };
    int count = mse_storage_collect_loop(&ops, out, out_truncated);
    IOObjectRelease(iter);
    return count;
}

typedef struct {
    int total;
    int acquired;
    int released;
} mse_storage_mock_ctx_t;

static int mse_storage_mock_next(void *ctx, uintptr_t *out_handle) {
    mse_storage_mock_ctx_t *m = (mse_storage_mock_ctx_t *)ctx;
    if (m->acquired >= m->total) {
        return 0;
    }
    m->acquired++;
    *out_handle = (uintptr_t)m->acquired;
    return 1;
}

static int mse_storage_mock_read(void *ctx, uintptr_t handle, mse_storage_device_t *item) {
    (void)ctx;
    item->registry_id = (uint64_t)handle;
    item->has_io_stats = 1;
    item->has_bytes_read = 1;
    item->bytes_read = (uint64_t)handle * 4096;
    return 1;
}

static void mse_storage_mock_release(void *ctx, uintptr_t handle) {
    (void)handle;
    mse_storage_mock_ctx_t *m = (mse_storage_mock_ctx_t *)ctx;
    m->released++;
}

int mse_storage_selftest_bounded_enum(int total_services, int *out_acquired, int *out_released, int *out_truncated) {
    mse_storage_mock_ctx_t m = {.total = total_services, .acquired = 0, .released = 0};
    mse_storage_enum_ops_t ops = {
        .ctx = &m,
        .next = mse_storage_mock_next,
        .read = mse_storage_mock_read,
        .release = mse_storage_mock_release,
    };
    mse_storage_device_t buf[MSE_MAX_STORAGE_DEVICES];
    int accepted = mse_storage_collect_loop(&ops, buf, out_truncated);
    if (out_acquired != NULL) *out_acquired = m.acquired;
    if (out_released != NULL) *out_released = m.released;
    return accepted;
}
