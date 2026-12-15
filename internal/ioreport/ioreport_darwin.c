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
typedef uint64_t        (*mse_fn_ChannelGetDriverID)(CFDictionaryRef);
typedef uint64_t        (*mse_fn_ChannelGetChannelID)(CFDictionaryRef);
typedef CFStringRef     (*mse_fn_ChannelGetSubGroup)(CFDictionaryRef);
typedef CFStringRef     (*mse_fn_ChannelGetChannelName)(CFDictionaryRef);
typedef CFStringRef     (*mse_fn_ChannelGetUnitLabel)(CFDictionaryRef);
typedef int32_t         (*mse_fn_ChannelGetFormat)(CFDictionaryRef);
typedef int64_t         (*mse_fn_SimpleGetIntegerValue)(CFDictionaryRef, int32_t);
typedef int32_t         (*mse_fn_StateGetCount)(CFDictionaryRef);
typedef CFStringRef     (*mse_fn_StateGetNameForIndex)(CFDictionaryRef, int32_t);
typedef int64_t         (*mse_fn_StateGetResidency)(CFDictionaryRef, int32_t);
typedef void            (*mse_fn_Iterate)(CFDictionaryRef, int (^)(CFDictionaryRef));

struct mse_ioreport_handle {
    void *lib;

    mse_fn_CopyChannelsInGroup   copy_channels;
    mse_fn_CreateSubscription    create_sub;
    mse_fn_CreateSamples         create_samples;
    mse_fn_ChannelGetDriverID    get_driver_id;
    mse_fn_ChannelGetChannelID   get_channel_id;
    mse_fn_ChannelGetSubGroup    get_subgroup;
    mse_fn_ChannelGetChannelName get_name;
    mse_fn_ChannelGetUnitLabel   get_unit;
    mse_fn_ChannelGetFormat      get_fmt;
    mse_fn_SimpleGetIntegerValue get_simple;
    mse_fn_StateGetCount         get_state_cnt;
    mse_fn_StateGetNameForIndex  get_state_name;
    mse_fn_StateGetResidency     get_residency;
    mse_fn_Iterate               iterate;

    mse_ior_sub_t          energy_sub;
    CFMutableDictionaryRef energy_ch;

    mse_ior_sub_t          gpu_sub;
    CFMutableDictionaryRef gpu_ch;
};

static uint64_t mse_fnv1a64_bytes(uint64_t h, const void *data, size_t len) {
    const uint8_t *p = (const uint8_t *)data;
    for (size_t i = 0; i < len; i++) {
        h ^= (uint64_t)p[i];
        h *= 1099511628211ULL;
    }
    return h;
}

static uint64_t mse_fnv1a64_str(uint64_t h, const char *s) {
    if (s == NULL) {
        return mse_fnv1a64_bytes(h, "", 1);
    }
    return mse_fnv1a64_bytes(h, s, strlen(s) + 1);
}

static int mse_ior_copy_cfstr(CFStringRef str, char *dst, size_t dst_size, int *out_truncated) {
    if (out_truncated != NULL) {
        *out_truncated = 0;
    }
    if (str == NULL || dst == NULL || dst_size < 2) {
        return 0;
    }
    CFIndex len = CFStringGetLength(str);
    CFIndex used = 0;
    CFIndex converted = CFStringGetBytes(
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
    if (out_truncated != NULL && converted < len) {
        *out_truncated = 1;
    }
    return used > 0;
}

static int mse_str_eq_ci(const char *a, const char *b) {
    if (a == NULL || b == NULL) {
        return 0;
    }
    while (*a != '\0' && *b != '\0') {
        if (tolower((unsigned char)*a) != tolower((unsigned char)*b)) {
            return 0;
        }
        a++;
        b++;
    }
    return *a == '\0' && *b == '\0';
}

/* Exact known subsystem aggregate channel names (prevents near-matching detail
 * channels like "PCPU Energy" from exhausting aggregate reservation slots). */
static int mse_ior_is_aggregate_channel(const char *ch) {
    return mse_str_eq_ci(ch, "GPU Energy") ||
           mse_str_eq_ci(ch, "CPU Energy") ||
           mse_str_eq_ci(ch, "ANE Energy") ||
           mse_str_eq_ci(ch, "DRAM Energy") ||
           mse_str_eq_ci(ch, "Package Energy") ||
           mse_str_eq_ci(ch, "SoC Energy") ||
           mse_str_eq_ci(ch, "GPU0") ||
           mse_str_eq_ci(ch, "GPU") ||
           mse_str_eq_ci(ch, "ANE0") ||
           mse_str_eq_ci(ch, "DRAM0") ||
           mse_str_eq_ci(ch, "ECPU") ||
           mse_str_eq_ci(ch, "PCPU") ||
           mse_str_eq_ci(ch, "MCPU");
}

/* Verifies whether a GPU_CLTM state name represents an active thermal clamp state.
 * Explicitly excludes OFF, NO_CLTM, NONE, IDLE, NOMINAL and unrecognized labels,
 * accepting verified clamp state labels (e.g. P1..P15, L1..L99, CLTM1..CLTM99). */
int mse_ioreport_is_cltm_clamp_state(const char *state_name) {
    if (state_name == NULL || state_name[0] == '\0') {
        return 0;
    }
    if (mse_str_eq_ci(state_name, "OFF") ||
        mse_str_eq_ci(state_name, "NO_CLTM") ||
        mse_str_eq_ci(state_name, "NONE") ||
        mse_str_eq_ci(state_name, "NOMINAL") ||
        mse_str_eq_ci(state_name, "IDLE") ||
        mse_str_eq_ci(state_name, "UNTHROTTLED")) {
        return 0;
    }
    /* Match P<n> or L<n> clamp states where n >= 1 (e.g. P1..P15 on Apple Silicon). */
    if ((state_name[0] == 'P' || state_name[0] == 'p' ||
         state_name[0] == 'L' || state_name[0] == 'l') &&
        isdigit((unsigned char)state_name[1])) {
        unsigned long lvl = 0;
        for (const char *p = state_name + 1; *p != '\0'; p++) {
            if (!isdigit((unsigned char)*p)) {
                return 0;
            }
            lvl = lvl * 10 + (unsigned long)(*p - '0');
        }
        return lvl >= 1;
    }
    /* Match CLTM<n> or CLTM_<n> where n >= 1. */
    if ((state_name[0] == 'C' || state_name[0] == 'c') &&
        (state_name[1] == 'L' || state_name[1] == 'l') &&
        (state_name[2] == 'T' || state_name[2] == 't') &&
        (state_name[3] == 'M' || state_name[3] == 'm')) {
        const char *p = state_name + 4;
        if (*p == '_' || *p == '-') {
            p++;
        }
        if (!isdigit((unsigned char)*p)) {
            return 0;
        }
        unsigned long lvl = 0;
        for (; *p != '\0'; p++) {
            if (!isdigit((unsigned char)*p)) {
                return 0;
            }
            lvl = lvl * 10 + (unsigned long)(*p - '0');
        }
        return lvl >= 1;
    }
    return 0;
}

uint64_t mse_ioreport_channel_hash(
    uint64_t driver_id,
    uint64_t channel_id,
    const char *subgroup,
    const char *channel,
    const char *unit
) {
    uint64_t h = 14695981039346656037ULL;
    h = mse_fnv1a64_bytes(h, &driver_id, sizeof(driver_id));
    h = mse_fnv1a64_bytes(h, &channel_id, sizeof(channel_id));
    h = mse_fnv1a64_str(h, subgroup);
    h = mse_fnv1a64_str(h, channel);
    h = mse_fnv1a64_str(h, unit);
    return h;
}

static void mse_ior_release_group(mse_ior_sub_t *sub, CFMutableDictionaryRef *ch) {
    if (*ch != NULL) {
        CFRelease(*ch);
        *ch = NULL;
    }
    if (*sub != NULL) {
        CFRelease(*sub);
        *sub = NULL;
    }
}

static void mse_ior_init_group(
    mse_ioreport_handle_t *h,
    const char *group_name,
    mse_ior_sub_t *out_sub,
    CFMutableDictionaryRef *out_ch
) {
    if (*out_sub != NULL && *out_ch != NULL) {
        return;
    }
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
    h->get_driver_id  = (mse_fn_ChannelGetDriverID)dlsym(lib, "IOReportChannelGetDriverID");
    h->get_channel_id = (mse_fn_ChannelGetChannelID)dlsym(lib, "IOReportChannelGetChannelID");
    h->get_subgroup   = (mse_fn_ChannelGetSubGroup)dlsym(lib, "IOReportChannelGetSubGroup");
    h->get_name       = (mse_fn_ChannelGetChannelName)dlsym(lib, "IOReportChannelGetChannelName");
    h->get_unit       = (mse_fn_ChannelGetUnitLabel)dlsym(lib, "IOReportChannelGetUnitLabel");
    h->get_fmt        = (mse_fn_ChannelGetFormat)dlsym(lib, "IOReportChannelGetFormat");
    h->get_simple     = (mse_fn_SimpleGetIntegerValue)dlsym(lib, "IOReportSimpleGetIntegerValue");
    h->get_state_cnt  = (mse_fn_StateGetCount)dlsym(lib, "IOReportStateGetCount");
    h->get_state_name = (mse_fn_StateGetNameForIndex)dlsym(lib, "IOReportStateGetNameForIndex");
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

void mse_ioreport_try_init_missing(mse_ioreport_handle_t *h) {
    if (h == NULL) {
        return;
    }
    if (h->energy_sub == NULL) {
        mse_ior_init_group(h, "Energy Model", &h->energy_sub, &h->energy_ch);
    }
    if (h->gpu_sub == NULL) {
        mse_ior_init_group(h, "GPU Stats", &h->gpu_sub, &h->gpu_ch);
    }
}

void mse_ioreport_reopen_energy(mse_ioreport_handle_t *h) {
    if (h == NULL) {
        return;
    }
    mse_ior_release_group(&h->energy_sub, &h->energy_ch);
    mse_ior_init_group(h, "Energy Model", &h->energy_sub, &h->energy_ch);
}

void mse_ioreport_reopen_gpu(mse_ioreport_handle_t *h) {
    if (h == NULL) {
        return;
    }
    mse_ior_release_group(&h->gpu_sub, &h->gpu_ch);
    mse_ior_init_group(h, "GPU Stats", &h->gpu_sub, &h->gpu_ch);
}

void mse_ioreport_close(mse_ioreport_handle_t *h) {
    if (h == NULL) {
        return;
    }
    mse_ior_release_group(&h->energy_sub, &h->energy_ch);
    mse_ior_release_group(&h->gpu_sub, &h->gpu_ch);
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
    uint64_t driver_id,
    uint64_t channel_id,
    const char *subgroup,
    const char *channel,
    const char *unit,
    int name_truncated,
    int64_t raw
) {
    if (out == NULL || non_agg_used == NULL || channel == NULL || unit == NULL) {
        return 0;
    }
    if (strcmp(unit, "nJ") != 0 && strcmp(unit, "uJ") != 0 &&
        strcmp(unit, "mJ") != 0 && strcmp(unit, "J") != 0) {
        return 0;
    }

    uint64_t id_hash = mse_ioreport_channel_hash(driver_id, channel_id, subgroup, channel, unit);

    /* Record zero observations separately without consuming positive capacity so Go can
     * invalidate prior baselines on counter resets rather than bridging power across 0. */
    if (raw <= 0) {
        if (raw == 0 && out->reset_count < MSE_MAX_IOREPORT_RESETS) {
            out->reset_hashes[out->reset_count++] = id_hash;
        }
        return 0;
    }

    /* Deduplicate by stable source identity BEFORE consuming budget slots. */
    for (int i = 0; i < out->energy_count; i++) {
        if (out->energy[i].id_hash == id_hash) {
            return 0;
        }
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
    dst->driver_id = driver_id;
    dst->channel_id = channel_id;
    dst->id_hash = id_hash;
    dst->name_truncated = name_truncated ? 1 : 0;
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

    if (h->energy_sub != NULL && h->energy_ch != NULL) {
        out->energy_subscribed = 1;
        CFDictionaryRef sample = h->create_samples(h->energy_sub, h->energy_ch, NULL);
        if (sample != NULL) {
            out->energy_sample_ok = 1;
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
                int ntrunc = 0;
                int utrunc = 0;
                if (!mse_ior_copy_cfstr(nm, nbuf, sizeof(nbuf), &ntrunc) ||
                    !mse_ior_copy_cfstr(un, ubuf, sizeof(ubuf), &utrunc)) {
                    return 0;
                }
                int64_t raw = h->get_simple(item, 0);
                char sbuf[64] = {0};
                int strunc = 0;
                if (h->get_subgroup != NULL) {
                    CFStringRef sg = h->get_subgroup(item);
                    if (sg != NULL) {
                        mse_ior_copy_cfstr(sg, sbuf, sizeof(sbuf), &strunc);
                    }
                }
                uint64_t drv_id = h->get_driver_id ? h->get_driver_id(item) : 0;
                uint64_t ch_id  = h->get_channel_id ? h->get_channel_id(item) : 0;
                mse_ioreport_append_energy_record(
                    out, &non_agg_used, drv_id, ch_id,
                    sbuf, nbuf, ubuf, (ntrunc || strunc), raw
                );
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
            h->iterate(sample, ^int(CFDictionaryRef item) {
                CFStringRef nm = h->get_name(item);
                CFStringRef sg = h->get_subgroup(item);
                char nbuf[96] = {0};
                char sbuf[96] = {0};
                if (nm != NULL) mse_ior_copy_cfstr(nm, nbuf, sizeof(nbuf), NULL);
                if (sg != NULL) mse_ior_copy_cfstr(sg, sbuf, sizeof(sbuf), NULL);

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
                } else if (fmt == 2 && strcmp(nbuf, "GPU_CLTM") == 0 &&
                           h->get_state_cnt && h->get_residency && h->get_state_name) {
                    int32_t cnt = h->get_state_cnt(item);
                    if (cnt > 0 && cnt <= 256) {
                        uint64_t ticks = 0;
                        uint64_t layout_hash = 14695981039346656037ULL;
                        layout_hash = mse_fnv1a64_bytes(layout_hash, &cnt, sizeof(cnt));
                        int clamp_states = 0;
                        int invalid = 0;

                        for (int32_t i = 0; i < cnt; i++) {
                            CFStringRef st_nm = h->get_state_name(item, i);
                            char st_buf[64] = {0};
                            if (st_nm == NULL || !mse_ior_copy_cfstr(st_nm, st_buf, sizeof(st_buf), NULL)) {
                                invalid = 1;
                                break;
                            }
                            layout_hash = mse_fnv1a64_str(layout_hash, st_buf);
                            if (mse_ioreport_is_cltm_clamp_state(st_buf)) {
                                clamp_states++;
                                int64_t res = h->get_residency(item, i);
                                if (res < 0) {
                                    invalid = 1;
                                    break;
                                }
                                ticks += (uint64_t)res;
                            }
                        }

                        if (!invalid && clamp_states > 0) {
                            out->has_cltm = 1;
                            out->cltm_states_count = (int)cnt;
                            out->cltm_clamp_states = clamp_states;
                            out->cltm_layout_hash = layout_hash;
                            out->cltm_throttled_ticks = ticks;
                        }
                    }
                }
                return 0;
            });
            CFRelease(sample);
        }
    }

    /* Succeed if at least one subscribed group produced a sample; Go handles per-group
     * retry/recovery independently so a failed sibling never discards valid telemetry. */
    if (!out->energy_sample_ok && !out->gpu_sample_ok) {
        return -1;
    }
    return 0;
}
