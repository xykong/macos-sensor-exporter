#include "ioreport_darwin.h"

#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>
#include <CoreFoundation/CoreFoundation.h>

typedef struct IOReportSubscriptionRef *mse_ior_sub_t;
typedef CFDictionaryRef (*mse_fn_CopyChannelsInGroup)(CFStringRef, CFStringRef, uint64_t, uint64_t, uint64_t);
typedef mse_ior_sub_t   (*mse_fn_CreateSubscription)(void *, CFMutableDictionaryRef, CFMutableDictionaryRef *, uint64_t, CFTypeRef);
typedef CFDictionaryRef (*mse_fn_CreateSamples)(mse_ior_sub_t, CFMutableDictionaryRef, CFTypeRef);
typedef CFStringRef     (*mse_fn_ChannelGetSubGroup)(CFDictionaryRef);
typedef CFStringRef     (*mse_fn_ChannelGetChannelName)(CFDictionaryRef);
typedef CFStringRef     (*mse_fn_ChannelGetUnitLabel)(CFDictionaryRef);
typedef int32_t         (*mse_fn_ChannelGetFormat)(CFDictionaryRef);
typedef int64_t         (*mse_fn_SimpleGetIntegerValue)(CFDictionaryRef, int32_t);
typedef int32_t         (*mse_fn_StateGetCount)(CFDictionaryRef);
typedef int64_t         (*mse_fn_StateGetResidency)(CFDictionaryRef, int32_t);
typedef void            (*mse_fn_Iterate)(CFDictionaryRef, int (^)(CFDictionaryRef));

struct mse_ioreport_handle {
    void *lib;

    mse_fn_CopyChannelsInGroup   copy_channels;
    mse_fn_CreateSubscription    create_sub;
    mse_fn_CreateSamples         create_samples;
    mse_fn_ChannelGetSubGroup    get_subgroup;
    mse_fn_ChannelGetChannelName get_name;
    mse_fn_ChannelGetUnitLabel   get_unit;
    mse_fn_ChannelGetFormat      get_fmt;
    mse_fn_SimpleGetIntegerValue get_simple;
    mse_fn_StateGetCount         get_state_cnt;
    mse_fn_StateGetResidency     get_residency;
    mse_fn_Iterate               iterate;

    mse_ior_sub_t          energy_sub;
    CFMutableDictionaryRef energy_ch;

    mse_ior_sub_t          gpu_sub;
    CFMutableDictionaryRef gpu_ch;
};

static void mse_ior_init_group(
    mse_ioreport_handle_t *h,
    const char *group_name,
    mse_ior_sub_t *out_sub,
    CFMutableDictionaryRef *out_ch
) {
    CFStringRef g = CFStringCreateWithCString(kCFAllocatorDefault, group_name, kCFStringEncodingUTF8);
    if (g == NULL) {
        return;
    }
    CFDictionaryRef ch = h->copy_channels(g, NULL, 0, 0, 0);
    CFRelease(g);
    if (ch == NULL) {
        return;
    }
    CFMutableDictionaryRef mch = CFDictionaryCreateMutableCopy(kCFAllocatorDefault, 0, ch);
    CFRelease(ch);
    if (mch == NULL) {
        return;
    }
    CFMutableDictionaryRef sub_ch = NULL;
    mse_ior_sub_t sub = h->create_sub(NULL, mch, &sub_ch, 0, NULL);
    CFRelease(mch);
    if (sub == NULL || sub_ch == NULL) {
        if (sub_ch != NULL) CFRelease(sub_ch);
        if (sub != NULL) CFRelease(sub);
        return;
    }
    *out_sub = sub;
    *out_ch = sub_ch;
}

mse_ioreport_handle_t *mse_ioreport_open(void) {
    void *lib = dlopen("/usr/lib/libIOReport.dylib", RTLD_LAZY);
    if (lib == NULL) {
        return NULL;
    }

    mse_ioreport_handle_t *h = (mse_ioreport_handle_t *)calloc(1, sizeof(*h));
    if (h == NULL) {
        dlclose(lib);
        return NULL;
    }
    h->lib = lib;

    h->copy_channels  = (mse_fn_CopyChannelsInGroup)dlsym(lib, "IOReportCopyChannelsInGroup");
    h->create_sub     = (mse_fn_CreateSubscription)dlsym(lib, "IOReportCreateSubscription");
    h->create_samples = (mse_fn_CreateSamples)dlsym(lib, "IOReportCreateSamples");
    h->get_subgroup   = (mse_fn_ChannelGetSubGroup)dlsym(lib, "IOReportChannelGetSubGroup");
    h->get_name       = (mse_fn_ChannelGetChannelName)dlsym(lib, "IOReportChannelGetChannelName");
    h->get_unit       = (mse_fn_ChannelGetUnitLabel)dlsym(lib, "IOReportChannelGetUnitLabel");
    h->get_fmt        = (mse_fn_ChannelGetFormat)dlsym(lib, "IOReportChannelGetFormat");
    h->get_simple     = (mse_fn_SimpleGetIntegerValue)dlsym(lib, "IOReportSimpleGetIntegerValue");
    h->get_state_cnt  = (mse_fn_StateGetCount)dlsym(lib, "IOReportStateGetCount");
    h->get_residency  = (mse_fn_StateGetResidency)dlsym(lib, "IOReportStateGetResidency");
    h->iterate        = (mse_fn_Iterate)dlsym(lib, "IOReportIterate");

    if (!h->copy_channels || !h->create_sub || !h->create_samples ||
        !h->get_name || !h->get_unit || !h->get_fmt ||
        !h->get_simple || !h->iterate) {
        mse_ioreport_close(h);
        return NULL;
    }

    mse_ior_init_group(h, "Energy Model", &h->energy_sub, &h->energy_ch);
    mse_ior_init_group(h, "GPU Stats", &h->gpu_sub, &h->gpu_ch);

    if (h->energy_sub == NULL && h->gpu_sub == NULL) {
        mse_ioreport_close(h);
        return NULL;
    }
    return h;
}

void mse_ioreport_close(mse_ioreport_handle_t *h) {
    if (h == NULL) {
        return;
    }
    if (h->energy_ch != NULL) CFRelease(h->energy_ch);
    if (h->energy_sub != NULL) CFRelease(h->energy_sub);
    if (h->gpu_ch != NULL) CFRelease(h->gpu_ch);
    if (h->gpu_sub != NULL) CFRelease(h->gpu_sub);
    if (h->lib != NULL) dlclose(h->lib);
    free(h);
}

static double mse_unit_to_joules(int64_t raw, const char *unit) {
    if (strcmp(unit, "nJ") == 0) {
        return (double)raw * 1e-9;
    }
    if (strcmp(unit, "uJ") == 0) {
        return (double)raw * 1e-6;
    }
    if (strcmp(unit, "mJ") == 0) {
        return (double)raw * 1e-3;
    }
    if (strcmp(unit, "J") == 0) {
        return (double)raw;
    }
    return 0.0;
}

int mse_ioreport_sample(mse_ioreport_handle_t *h, mse_ioreport_snapshot_t *out) {
    if (h == NULL || out == NULL) {
        return -1;
    }
    memset(out, 0, sizeof(*out));

    if (h->energy_sub != NULL && h->energy_ch != NULL) {
        CFDictionaryRef sample = h->create_samples(h->energy_sub, h->energy_ch, NULL);
        if (sample != NULL) {
            h->iterate(sample, ^int(CFDictionaryRef item) {
                if (out->energy_count >= MSE_MAX_IOREPORT_ENERGY) {
                    return 0;
                }
                if (h->get_fmt(item) != 1) {
                    return 0;
                }
                CFStringRef nm = h->get_name(item);
                CFStringRef un = h->get_unit(item);
                if (nm == NULL || un == NULL) {
                    return 0;
                }
                char nbuf[96] = {0};
                char ubuf[32] = {0};
                CFStringGetCString(nm, nbuf, sizeof(nbuf), kCFStringEncodingUTF8);
                CFStringGetCString(un, ubuf, sizeof(ubuf), kCFStringEncodingUTF8);
                if (strcmp(ubuf, "nJ") != 0 && strcmp(ubuf, "uJ") != 0 &&
                    strcmp(ubuf, "mJ") != 0 && strcmp(ubuf, "J") != 0) {
                    return 0;
                }
                int64_t raw = h->get_simple(item, 0);
                if (raw < 0) {
                    return 0;
                }
                mse_ioreport_energy_t *dst = &out->energy[out->energy_count++];
                strncpy(dst->channel, nbuf, sizeof(dst->channel) - 1);
                strncpy(dst->unit, ubuf, sizeof(dst->unit) - 1);
                dst->raw_value = raw;
                dst->value_joules = mse_unit_to_joules(raw, ubuf);
                return 0;
            });
            CFRelease(sample);
        }
    }

    if (h->gpu_sub != NULL && h->gpu_ch != NULL && h->get_subgroup != NULL) {
        CFDictionaryRef sample = h->create_samples(h->gpu_sub, h->gpu_ch, NULL);
        if (sample != NULL) {
            out->has_throttle = 1;
            h->iterate(sample, ^int(CFDictionaryRef item) {
                CFStringRef nm = h->get_name(item);
                CFStringRef sg = h->get_subgroup(item);
                char nbuf[96] = {0};
                char sbuf[96] = {0};
                if (nm != NULL) CFStringGetCString(nm, nbuf, sizeof(nbuf), kCFStringEncodingUTF8);
                if (sg != NULL) CFStringGetCString(sg, sbuf, sizeof(sbuf), kCFStringEncodingUTF8);

                int32_t fmt = h->get_fmt(item);
                if (fmt == 1 && strcmp(sbuf, "UV Warn State") == 0) {
                    int64_t v = h->get_simple(item, 0);
                    if (v >= 0) {
                        if (strcmp(nbuf, "UVWarn Instances") == 0) out->uv_warn_instances = (uint64_t)v;
                        if (strcmp(nbuf, "UVWarn Active") == 0)    out->uv_warn_active = (uint64_t)v;
                    }
                } else if (fmt == 2 && strcmp(nbuf, "GPU_CLTM") == 0 && h->get_state_cnt && h->get_residency) {
                    int32_t cnt = h->get_state_cnt(item);
                    out->cltm_states_count = (int)cnt;
                    /* State index 0 is unthrottled nominal; indices >= 1 represent CLTM thermal clamp levels. */
                    for (int32_t i = 1; i < cnt; i++) {
                        if (h->get_residency(item, i) > 0) {
                            out->cltm_non_zero = 1;
                            break;
                        }
                    }
                }
                return 0;
            });
            CFRelease(sample);
        }
    }

    return 0;
}
