#include "ioreport_darwin.h"

#include <ctype.h>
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

static int mse_ior_copy_cfstr(CFStringRef str, char *dst, size_t dst_size) {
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

static int mse_str_contains_ci(const char *haystack, const char *needle) {
    if (haystack == NULL || needle == NULL || needle[0] == '\0') {
        return 0;
    }
    size_t nlen = strlen(needle);
    for (const char *p = haystack; *p != '\0'; p++) {
        size_t i = 0;
        while (i < nlen && p[i] != '\0' &&
               tolower((unsigned char)p[i]) == tolower((unsigned char)needle[i])) {
            i++;
        }
        if (i == nlen) {
            return 1;
        }
    }
    return 0;
}

static int mse_ior_is_aggregate_channel(const char *ch) {
    return mse_str_contains_ci(ch, "gpu") ||
           mse_str_contains_ci(ch, "ane") ||
           mse_str_contains_ci(ch, "dram") ||
           mse_str_contains_ci(ch, "cpu energy") ||
           mse_str_contains_ci(ch, "package") ||
           mse_str_contains_ci(ch, "soc");
}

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

int mse_ioreport_append_energy_record(
    mse_ioreport_snapshot_t *out,
    int *non_agg_used,
    const char *subgroup,
    const char *channel,
    const char *unit,
    int64_t raw
) {
    if (out == NULL || non_agg_used == NULL || channel == NULL || unit == NULL) {
        return 0;
    }
    if (strcmp(unit, "nJ") != 0 && strcmp(unit, "uJ") != 0 &&
        strcmp(unit, "mJ") != 0 && strcmp(unit, "J") != 0) {
        return 0;
    }
    /* Filter frozen/zero channels BEFORE consuming buffer capacity so
     * nonzero subsystems (e.g. GPU Energy) are never crowded out. */
    if (raw <= 0) {
        return 0;
    }

    const int non_agg_limit = MSE_MAX_IOREPORT_ENERGY - MSE_IOREPORT_RESERVED_AGG;
    int is_agg = mse_ior_is_aggregate_channel(channel);
    if (out->energy_count >= MSE_MAX_IOREPORT_ENERGY ||
        (!is_agg && *non_agg_used >= non_agg_limit)) {
        out->energy_overflow++;
        return 0;
    }

    mse_ioreport_energy_t *dst = &out->energy[out->energy_count++];
    if (!is_agg) {
        (*non_agg_used)++;
    }
    memset(dst, 0, sizeof(*dst));
    if (subgroup != NULL) {
        strncpy(dst->subgroup, subgroup, sizeof(dst->subgroup) - 1);
    }
    strncpy(dst->channel, channel, sizeof(dst->channel) - 1);
    strncpy(dst->unit, unit, sizeof(dst->unit) - 1);
    dst->raw_value = raw;
    dst->value_joules = mse_unit_to_joules(raw, unit);
    return 1;
}

int mse_ioreport_sample(mse_ioreport_handle_t *h, mse_ioreport_snapshot_t *out) {
    if (h == NULL || out == NULL) {
        return -1;
    }
    memset(out, 0, sizeof(*out));

    int any_sample_ok = 0;

    if (h->energy_sub != NULL && h->energy_ch != NULL) {
        out->energy_subscribed = 1;
        CFDictionaryRef sample = h->create_samples(h->energy_sub, h->energy_ch, NULL);
        if (sample != NULL) {
            out->energy_sample_ok = 1;
            any_sample_ok = 1;
            __block int non_agg_used = 0;

            h->iterate(sample, ^int(CFDictionaryRef item) {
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
                if (!mse_ior_copy_cfstr(nm, nbuf, sizeof(nbuf)) ||
                    !mse_ior_copy_cfstr(un, ubuf, sizeof(ubuf))) {
                    return 0;
                }
                int64_t raw = h->get_simple(item, 0);
                char sbuf[64] = {0};
                if (h->get_subgroup != NULL) {
                    CFStringRef sg = h->get_subgroup(item);
                    if (sg != NULL) {
                        mse_ior_copy_cfstr(sg, sbuf, sizeof(sbuf));
                    }
                }
                mse_ioreport_append_energy_record(out, &non_agg_used, sbuf, nbuf, ubuf, raw);
                return 0;
            });
            CFRelease(sample);
        }
    }

    if (h->gpu_sub != NULL && h->gpu_ch != NULL && h->get_subgroup != NULL) {
        out->gpu_subscribed = 1;
        CFDictionaryRef sample = h->create_samples(h->gpu_sub, h->gpu_ch, NULL);
        if (sample != NULL) {
            out->gpu_sample_ok = 1;
            any_sample_ok = 1;
            h->iterate(sample, ^int(CFDictionaryRef item) {
                CFStringRef nm = h->get_name(item);
                CFStringRef sg = h->get_subgroup(item);
                char nbuf[96] = {0};
                char sbuf[96] = {0};
                if (nm != NULL) mse_ior_copy_cfstr(nm, nbuf, sizeof(nbuf));
                if (sg != NULL) mse_ior_copy_cfstr(sg, sbuf, sizeof(sbuf));

                int32_t fmt = h->get_fmt(item);
                if (fmt == 1 && strcmp(sbuf, "UV Warn State") == 0) {
                    int64_t v = h->get_simple(item, 0);
                    if (v >= 0) {
                        if (strcmp(nbuf, "UVWarn Instances") == 0) {
                            out->uv_warn_instances = (uint64_t)v;
                            out->has_uv_warn_instances = 1;
                        }
                        if (strcmp(nbuf, "UVWarn Active") == 0) {
                            out->uv_warn_active = (uint64_t)v;
                            out->has_uv_warn_active = 1;
                        }
                    }
                } else if (fmt == 2 && strcmp(nbuf, "GPU_CLTM") == 0 && h->get_state_cnt && h->get_residency) {
                    int32_t cnt = h->get_state_cnt(item);
                    if (cnt > 0) {
                        out->has_cltm = 1;
                        out->cltm_states_count = (int)cnt;
                        uint64_t ticks = 0;
                        /* State index 0 is unthrottled nominal; indices >= 1 are CLTM clamp levels. */
                        for (int32_t i = 1; i < cnt; i++) {
                            int64_t res = h->get_residency(item, i);
                            if (res > 0) {
                                ticks += (uint64_t)res;
                            }
                        }
                        out->cltm_throttled_ticks = ticks;
                    }
                }
                return 0;
            });
            CFRelease(sample);
        }
    }

    if (!any_sample_ok ||
        (out->energy_subscribed && !out->energy_sample_ok) ||
        (out->gpu_subscribed && !out->gpu_sample_ok)) {
        return -1;
    }
    return 0;
}
