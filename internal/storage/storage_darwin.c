#include "storage_darwin.h"

#include <stdio.h>
#include <string.h>
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/IOCFPlugIn.h>
#include <IOKit/storage/nvme/NVMeSMARTLibExternal.h>

static uint64_t mse_sdict_u64(CFDictionaryRef d, CFStringRef k) {
    if (d == NULL || k == NULL) {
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
    return (uint64_t)sv;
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
                        CFStringGetCString((CFStringRef)bsd, out, 64, kCFStringEncodingUTF8);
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
                    out->has_io_stats    = 1;
                    out->bytes_read      = mse_sdict_u64(st, CFSTR("Bytes (Read)"));
                    out->bytes_written   = mse_sdict_u64(st, CFSTR("Bytes (Write)"));
                    out->ops_read        = mse_sdict_u64(st, CFSTR("Operations (Read)"));
                    out->ops_written     = mse_sdict_u64(st, CFSTR("Operations (Write)"));
                    out->errors_read     = mse_sdict_u64(st, CFSTR("Errors (Read)"));
                    out->errors_written  = mse_sdict_u64(st, CFSTR("Errors (Write)"));
                    out->retries_read    = mse_sdict_u64(st, CFSTR("Retries (Read)"));
                    out->retries_written = mse_sdict_u64(st, CFSTR("Retries (Write)"));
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
            out->has_smart           = 1;
            out->temp_celsius        = (double)data.TEMPERATURE - 273.15;
            out->avail_spare_ratio   = (double)data.AVAILABLE_SPARE / 100.0;
            out->spare_thresh_ratio  = (double)data.AVAILABLE_SPARE_THRESHOLD / 100.0;
            out->pct_used_ratio      = (double)data.PERCENTAGE_USED / 100.0;
            out->critical_warning    = data.CRITICAL_WARNING;
            out->media_errors        = data.MEDIA_ERRORS[0];
            /* NVMe spec: Data Units are reported in units of 1000 x 512 bytes = 512,000 bytes. */
            out->smart_bytes_written = (double)data.DATA_UNITS_WRITTEN[0] * 512000.0;
            out->smart_bytes_read    = (double)data.DATA_UNITS_READ[0] * 512000.0;
            out->power_on_hours      = data.POWER_ON_HOURS[0];
            out->unsafe_shutdowns    = data.UNSAFE_SHUTDOWNS[0];
        }
        (*smart)->Release(smart);
    }
    IODestroyPlugInInterface(plug);
}

int mse_storage_collect(mse_storage_device_t out[MSE_MAX_STORAGE_DEVICES]) {
    if (out == NULL) {
        return 0;
    }

    CFMutableDictionaryRef match = IOServiceMatching("IOBlockStorageDevice");
    if (match == NULL) {
        return 0;
    }

    io_iterator_t iter = IO_OBJECT_NULL;
    if (IOServiceGetMatchingServices(kIOMainPortDefault, match, &iter) != KERN_SUCCESS) {
        return 0;
    }

    int count = 0;
    io_service_t svc = IO_OBJECT_NULL;
    while ((svc = IOIteratorNext(iter)) != IO_OBJECT_NULL && count < MSE_MAX_STORAGE_DEVICES) {
        mse_storage_device_t item;
        memset(&item, 0, sizeof(item));

        CFTypeRef dchars = IORegistryEntryCreateCFProperty(svc, CFSTR("Device Characteristics"), kCFAllocatorDefault, 0);
        if (dchars != NULL) {
            if (CFGetTypeID(dchars) == CFDictionaryGetTypeID()) {
                CFTypeRef pname = CFDictionaryGetValue((CFDictionaryRef)dchars, CFSTR("Product Name"));
                if (pname != NULL && CFGetTypeID(pname) == CFStringGetTypeID()) {
                    CFStringGetCString((CFStringRef)pname, item.model, sizeof(item.model), kCFStringEncodingUTF8);
                }
            }
            CFRelease(dchars);
        }

        mse_find_bsd_name(svc, item.device);
        mse_read_driver_stats(svc, &item);
        mse_read_nvme_smart(svc, &item);

        if (item.has_io_stats || item.has_smart) {
            if (item.device[0] == '\0') {
                snprintf(item.device, sizeof(item.device), "storage_%d", count);
            }
            if (item.model[0] == '\0') {
                snprintf(item.model, sizeof(item.model), "unknown");
            }
            out[count++] = item;
        }
        IOObjectRelease(svc);
    }

    IOObjectRelease(iter);
    return count;
}
