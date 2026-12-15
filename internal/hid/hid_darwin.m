#include "hid_darwin.h"

#import <Foundation/Foundation.h>
#import <IOKit/hidsystem/IOHIDEventSystemClient.h>
#include <stdlib.h>
#include <string.h>

typedef struct __IOHIDEvent         *IOHIDEventRef;
typedef struct __IOHIDServiceClient *IOHIDServiceClientRef;
typedef double                       IOHIDFloat;

/* Annotate private CoreFoundation constructors/copiers with CF_RETURNS_RETAINED
 * so clang static analyzer enforces 100% leak-free ownership at compile time. */
extern IOHIDEventSystemClientRef IOHIDEventSystemClientCreate(CFAllocatorRef allocator) CF_RETURNS_RETAINED;
extern int IOHIDEventSystemClientSetMatching(IOHIDEventSystemClientRef client, CFDictionaryRef match);
extern IOHIDEventRef IOHIDServiceClientCopyEvent(IOHIDServiceClientRef service, int64_t type, int32_t options, int64_t timestamp) CF_RETURNS_RETAINED;
extern CFTypeRef IOHIDServiceClientCopyProperty(IOHIDServiceClientRef service, CFStringRef property) CF_RETURNS_RETAINED;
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

static NSDictionary *mse_hid_matching(int page, int usage) {
    return @{
        @"PrimaryUsagePage" : @(page),
        @"PrimaryUsage"     : @(usage),
    };
}

static char *mse_hid_query_category(
    IOHIDEventSystemClientRef client,
    int page,
    int usage,
    int event_type,
    double scale,
    int fix_tdev_sp78,
    int *out_count
) {
    NSDictionary *match = mse_hid_matching(page, usage);
    IOHIDEventSystemClientSetMatching(client, (__bridge CFDictionaryRef)match);

    MSE_CF_AUTORELEASE CFArrayRef services = IOHIDEventSystemClientCopyServices(client);
    if (services == NULL) {
        return strdup("");
    }

    CFIndex count = CFArrayGetCount(services);
    if (out_count != NULL) {
        *out_count += (int)count;
    }
    if (count <= 0) {
        return strdup("");
    }

    NSMutableString *buf = [NSMutableString stringWithCapacity:(NSUInteger)(count * 32)];
    for (CFIndex i = 0; i < count; i++) {
        @autoreleasepool {
            IOHIDServiceClientRef sc = (IOHIDServiceClientRef)CFArrayGetValueAtIndex(services, i);
            if (sc == NULL) {
                continue;
            }

            MSE_CF_AUTORELEASE CFTypeRef prop = IOHIDServiceClientCopyProperty(sc, CFSTR("Product"));
            NSString *name = @"noname";
            if (prop != NULL && CFGetTypeID(prop) == CFStringGetTypeID()) {
                name = (__bridge NSString *)prop;
            }

            MSE_CF_AUTORELEASE IOHIDEventRef event = IOHIDServiceClientCopyEvent(sc, event_type, 0, 0);
            if (event == NULL) {
                continue;
            }

            double val = IOHIDEventGetFloatValue(event, MSE_HID_EVENT_FIELD(event_type)) * scale;

            /* Apple Silicon PMU tdevN sensors occasionally emit raw sp78 (degC * 256). */
            if (fix_tdev_sp78 && val > MSE_SP78_RAW_THRESHOLD) {
                NSRange r = [name rangeOfString:@"tdev"];
                if (r.location != NSNotFound && r.location + 4 < [name length]) {
                    unichar ch = [name characterAtIndex:(r.location + 4)];
                    if (ch >= '1' && ch <= '9') {
                        val = val / 256.0;
                    }
                }
            }

            const char *cname = [name UTF8String];
            if (cname != NULL && cname[0] != '\0') {
                [buf appendFormat:@"%s:%.6f\n", cname, val];
            }
        }
    }

    const char *utf8 = [buf UTF8String];
    return strdup(utf8 != NULL ? utf8 : "");
}

mse_hid_snapshot_t mse_hid_collect_all(void) {
    mse_hid_snapshot_t snap;
    snap.currents = NULL;
    snap.voltages = NULL;
    snap.thermals = NULL;
    snap.service_count = 0;

    @autoreleasepool {
        IOHIDEventSystemClientRef client = IOHIDEventSystemClientCreate(kCFAllocatorDefault);
        if (client != NULL) {
            int total = 0;
            snap.currents = mse_hid_query_category(client, 0xff08, 2, MSE_HID_EVENT_POWER, 0.001, 0, &total);
            snap.voltages = mse_hid_query_category(client, 0xff08, 3, MSE_HID_EVENT_POWER, 0.001, 0, &total);
            snap.thermals = mse_hid_query_category(client, 0xff00, 5, MSE_HID_EVENT_TEMP,  1.0,   1, &total);
            snap.service_count = total;
            /* Always release client strictly AFTER all CFArrayRef service lists are released. */
            mse_cf_safe_release(client);
        }
    }

    if (snap.currents == NULL) snap.currents = strdup("");
    if (snap.voltages == NULL) snap.voltages = strdup("");
    if (snap.thermals == NULL) snap.thermals = strdup("");
    return snap;
}

void mse_hid_snapshot_free(mse_hid_snapshot_t *snap) {
    if (snap == NULL) {
        return;
    }
    free(snap->currents);
    free(snap->voltages);
    free(snap->thermals);
    snap->currents = NULL;
    snap->voltages = NULL;
    snap->thermals = NULL;
    snap->service_count = 0;
}
