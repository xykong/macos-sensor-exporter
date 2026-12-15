#include "hid_darwin.h"

#import <Foundation/Foundation.h>
#import <IOKit/hidsystem/IOHIDEventSystemClient.h>
#import <IOKit/hidsystem/IOHIDServiceClient.h>
#include <stdlib.h>
#include <string.h>

typedef struct __IOHIDEvent *IOHIDEventRef;
typedef double               IOHIDFloat;

/* Annotate private CoreFoundation constructors/copiers with CF_RETURNS_RETAINED
 * so clang static analyzer enforces 100% leak-free ownership at compile time. */
extern IOHIDEventSystemClientRef IOHIDEventSystemClientCreate(CFAllocatorRef allocator) CF_RETURNS_RETAINED;
extern void IOHIDEventSystemClientSetMatching(IOHIDEventSystemClientRef client, CFDictionaryRef match);
extern IOHIDEventRef IOHIDServiceClientCopyEvent(IOHIDServiceClientRef service, int64_t type, int32_t options, int64_t timestamp) CF_RETURNS_RETAINED;
extern IOHIDFloat IOHIDEventGetFloatValue(IOHIDEventRef event, int32_t field);

#define MSE_HID_EVENT_FIELD(type) ((type) << 16)
#define MSE_HID_EVENT_TEMP        15
#define MSE_HID_EVENT_POWER       25
#define MSE_SP78_RAW_THRESHOLD    130.0

static void mse_cf_safe_release(CFTypeRef ref) {
    if (ref != NULL) {
        CFRelease(ref);
    }
}

static void mse_cf_cleanup(void *ptr) {
    CFTypeRef *ref_ptr = (CFTypeRef *)ptr;
    if (ref_ptr != NULL && *ref_ptr != NULL) {
        CFRelease(*ref_ptr);
        *ref_ptr = NULL;
    }
}

#define MSE_CF_AUTORELEASE __attribute__((cleanup(mse_cf_cleanup)))

static int mse_hid_copy_cfstring_utf8(CFStringRef str, char *dst, size_t dst_size) {
    if (str == NULL || dst == NULL || dst_size < 2) {
        return 0;
    }
    CFIndex len = CFStringGetLength(str);
    CFIndex used = 0;
    CFStringGetBytes(
        str,
        CFRangeMake(0, len),
        kCFStringEncodingUTF8,
        '?',
        false,
        (UInt8 *)dst,
        (CFIndex)(dst_size - 1),
        &used
    );
    if (used < 0 || (size_t)used >= dst_size) {
        used = 0;
    }
    dst[used] = '\0';
    return used > 0;
}

static NSDictionary *mse_hid_matching(int page, int usage) {
    return @{
        @"PrimaryUsagePage" : @(page),
        @"PrimaryUsage"     : @(usage),
    };
}

static void mse_hid_query_category(
    IOHIDEventSystemClientRef client,
    int page,
    int usage,
    int event_type,
    mse_hid_category_t category,
    double scale,
    int fix_tdev_sp78,
    mse_hid_snapshot_t *snap
) {
    NSDictionary *match = mse_hid_matching(page, usage);
    IOHIDEventSystemClientSetMatching(client, (__bridge CFDictionaryRef)match);

    MSE_CF_AUTORELEASE CFArrayRef services = IOHIDEventSystemClientCopyServices(client);
    if (services == NULL) {
        return;
    }
    snap->enum_ok = 1;

    CFIndex count = CFArrayGetCount(services);
    if (count <= 0) {
        return;
    }
    snap->service_count += (int)count;

    for (CFIndex i = 0; i < count; i++) {
        @autoreleasepool {
            IOHIDServiceClientRef sc = (IOHIDServiceClientRef)CFArrayGetValueAtIndex(services, i);
            if (sc == NULL) {
                continue;
            }

            if (snap->reading_count >= MSE_MAX_HID_READINGS) {
                snap->truncated = 1;
                continue;
            }

            MSE_CF_AUTORELEASE IOHIDEventRef event = IOHIDServiceClientCopyEvent(sc, event_type, 0, 0);
            if (event == NULL) {
                continue;
            }

            double val = IOHIDEventGetFloatValue(event, MSE_HID_EVENT_FIELD(event_type)) * scale;

            char name_buf[sizeof(snap->readings[0].name)] = {0};
            MSE_CF_AUTORELEASE CFTypeRef prop = IOHIDServiceClientCopyProperty(sc, CFSTR("Product"));
            if (prop != NULL && CFGetTypeID(prop) == CFStringGetTypeID()) {
                if (!mse_hid_copy_cfstring_utf8((CFStringRef)prop, name_buf, sizeof(name_buf))) {
                    strncpy(name_buf, "noname", sizeof(name_buf) - 1);
                }
            } else {
                strncpy(name_buf, "noname", sizeof(name_buf) - 1);
            }

            /* Apple Silicon PMU tdev0..tdev9 sensors occasionally emit raw sp78 (degC * 256). */
            if (fix_tdev_sp78 && val > MSE_SP78_RAW_THRESHOLD) {
                const char *p = strstr(name_buf, "tdev");
                if (p != NULL && p[4] >= '0' && p[4] <= '9') {
                    val = val / 256.0;
                }
            }

            /* Stable IORegistry ID from Get rule (unretained). */
            uint64_t sid = 0;
            CFTypeRef reg_id = IOHIDServiceClientGetRegistryID(sc);
            if (reg_id != NULL && CFGetTypeID(reg_id) == CFNumberGetTypeID()) {
                int64_t tmp = 0;
                if (CFNumberGetValue((CFNumberRef)reg_id, kCFNumberSInt64Type, &tmp) && tmp > 0) {
                    sid = (uint64_t)tmp;
                }
            }

            mse_hid_reading_t *dst = &snap->readings[snap->reading_count++];
            dst->category = category;
            dst->service_id = sid;
            memcpy(dst->name, name_buf, sizeof(dst->name));
            dst->value = val;
        }
    }
}

mse_hid_snapshot_t mse_hid_collect_all(void) {
    mse_hid_snapshot_t snap;
    memset(&snap, 0, sizeof(snap));

    @autoreleasepool {
        IOHIDEventSystemClientRef client = IOHIDEventSystemClientCreate(kCFAllocatorDefault);
        if (client != NULL) {
            snap.client_ok = 1;
            snap.readings = (mse_hid_reading_t *)calloc(MSE_MAX_HID_READINGS, sizeof(mse_hid_reading_t));
            if (snap.readings != NULL) {
                mse_hid_query_category(client, 0xff08, 2, MSE_HID_EVENT_POWER, MSE_HID_CAT_CURRENT, 0.001, 0, &snap);
                mse_hid_query_category(client, 0xff08, 3, MSE_HID_EVENT_POWER, MSE_HID_CAT_VOLTAGE, 0.001, 0, &snap);
                mse_hid_query_category(client, 0xff00, 5, MSE_HID_EVENT_TEMP,  MSE_HID_CAT_TEMP,    1.0,   1, &snap);
                if (snap.enum_ok == 0) {
                    /* On healthy Intel Macs, Apple Silicon PMU matching returns NULL because 0
                     * PMU services exist, whereas an unfiltered CopyServices still returns the
                     * host's standard HID services. If unfiltered CopyServices also returns NULL,
                     * HID enumeration itself failed/is denied and enum_ok stays 0. */
                    IOHIDEventSystemClientSetMatching(client, NULL);
                    MSE_CF_AUTORELEASE CFArrayRef all_services = IOHIDEventSystemClientCopyServices(client);
                    if (all_services != NULL) {
                        snap.enum_ok = 1;
                    }
                }
            } else {
                snap.client_ok = 0;
            }
            /* Always release client strictly AFTER all CFArrayRef service lists are released. */
            mse_cf_safe_release(client);
        }
    }

    return snap;
}

void mse_hid_snapshot_free(mse_hid_snapshot_t *snap) {
    if (snap == NULL) {
        return;
    }
    free(snap->readings);
    snap->readings = NULL;
    snap->reading_count = 0;
    snap->service_count = 0;
    snap->client_ok = 0;
    snap->enum_ok = 0;
    snap->truncated = 0;
}
