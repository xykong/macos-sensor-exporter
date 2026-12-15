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

/* Streams ALL UTF-8 bytes of a CFString into FNV-1a-64 before any display truncation
 * so arbitrarily long names with identical prefixes hash distinctly. */
static uint64_t mse_fnv1a64_cfstr(uint64_t h, CFStringRef str) {
    if (str == NULL) {
        return mse_fnv1a64_bytes(h, "", 1);
    }
    CFIndex total = CFStringGetLength(str);
    CFIndex pos = 0;
    UInt8 chunk[128];
    while (pos < total) {
        CFIndex used = 0;
        CFIndex converted = CFStringGetBytes(
            str,
            CFRangeMake(pos, total - pos),
            kCFStringEncodingUTF8,
            '?',
            false,
            chunk,
            (CFIndex)sizeof(chunk),
            &used
        );
        if (converted <= 0) {
            break;
        }
        if (used > 0) {
            h = mse_fnv1a64_bytes(h, chunk, (size_t)used);
        }
        pos += converted;
    }
    uint8_t nul = 0;
    return mse_fnv1a64_bytes(h, &nul, 1);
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
    /* Reject strings containing embedded NUL bytes so C-string parsers never see a truncated prefix. */
    if (used > 0 && memchr(dst, '\0', (size_t)used) != NULL) {
        dst[0] = '\0';
        if (out_truncated != NULL) {
            *out_truncated = 1;
        }
        return 0;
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

/* Maps exact known subsystem aggregate names to per-family reservation buckets (0..12),
 * or -1 for non-aggregate detail channels. Capping each family prevents e.g. 64 distinct
 * CPU Energy providers from displacing GPU Energy. */
static int mse_ior_aggregate_family(const char *ch) {
    static const char *const families[] = {
        "GPU Energy",
        "CPU Energy",
        "ANE Energy",
        "DRAM Energy",
        "Package Energy",
        "SoC Energy",
        "GPU0",
        "GPU",
        "ANE0",
        "DRAM0",
        "ECPU",
        "PCPU",
        "MCPU",
    };
    for (int i = 0; i < (int)(sizeof(families) / sizeof(families[0])); i++) {
        if (mse_str_eq_ci(ch, families[i])) {
            return i;
        }
    }
    return -1;
}

/* Classifies a GPU_CLTM state name strictly (canonical decimal spelling only, no leading zeros):
 *   1 = verified thermal clamp state (P1..P31, L1..L31, CLTM1..CLTM31, CLTM_1..CLTM_31)
 *   0 = verified non-clamp state (OFF, NO_CLTM, NONE, NOMINAL, IDLE, UNTHROTTLED)
 *  -1 = unknown / non-canonical layout (causes entire CLTM sample to be suppressed). */
static int mse_parse_canonical_clamp_level(const char *p) {
    if (p == NULL || *p < '1' || *p > '9') {
        /* Reject empty strings and leading zeros (e.g. P0, P01, CLTM_0002). */
        return 0;
    }
    unsigned long lvl = 0;
    int digits = 0;
    for (; *p != '\0'; p++) {
        if (*p < '0' || *p > '9') {
            return 0;
        }
        digits++;
        if (digits > 2) {
            return 0;
        }
        lvl = lvl * 10 + (unsigned long)(*p - '0');
    }
    return (lvl >= 1 && lvl <= 31) ? 1 : 0;
}

int mse_ioreport_classify_cltm_state(const char *state_name) {
    if (state_name == NULL || state_name[0] == '\0') {
        return -1;
    }
    if (mse_str_eq_ci(state_name, "OFF") ||
        mse_str_eq_ci(state_name, "NO_CLTM") ||
        mse_str_eq_ci(state_name, "NONE") ||
        mse_str_eq_ci(state_name, "NOMINAL") ||
        mse_str_eq_ci(state_name, "IDLE") ||
        mse_str_eq_ci(state_name, "UNTHROTTLED")) {
        return 0;
    }
    if (state_name[0] == 'P' || state_name[0] == 'p' ||
        state_name[0] == 'L' || state_name[0] == 'l') {
        return mse_parse_canonical_clamp_level(state_name + 1) ? 1 : -1;
    }
    if ((state_name[0] == 'C' || state_name[0] == 'c') &&
        (state_name[1] == 'L' || state_name[1] == 'l') &&
        (state_name[2] == 'T' || state_name[2] == 't') &&
        (state_name[3] == 'M' || state_name[3] == 'm')) {
        const char *p = state_name + 4;
        if (*p == '_') {
            p++;
        }
        return mse_parse_canonical_clamp_level(p) ? 1 : -1;
    }
    return -1;
}

int mse_ioreport_classify_cltm_bytes(const char *buf, size_t len) {
    if (buf == NULL || len == 0 || len >= 64) {
        return -1;
    }
    if (memchr(buf, '\0', len) != NULL) {
        return -1;
    }
    char tmp[64];
    memcpy(tmp, buf, len);
    tmp[len] = '\0';
    return mse_ioreport_classify_cltm_state(tmp);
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

static uint64_t mse_ior_cf_channel_hash(
    uint64_t driver_id,
    uint64_t channel_id,
    CFStringRef subgroup,
    CFStringRef channel,
    CFStringRef unit
) {
    uint64_t h = 14695981039346656037ULL;
    h = mse_fnv1a64_bytes(h, &driver_id, sizeof(driver_id));
    h = mse_fnv1a64_bytes(h, &channel_id, sizeof(channel_id));
    h = mse_fnv1a64_cfstr(h, subgroup);
    h = mse_fnv1a64_cfstr(h, channel);
    h = mse_fnv1a64_cfstr(h, unit);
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

static void mse_ior_record_anon_collision(mse_ioreport_snapshot_t *out, uint64_t id_hash) {
    for (int i = 0; i < out->anon_collision_count; i++) {
        if (out->anon_collision_hashes[i] == id_hash) {
            return;
        }
    }
    if (out->anon_collision_count < MSE_MAX_IOREPORT_RESETS) {
        out->anon_collision_hashes[out->anon_collision_count++] = id_hash;
    } else {
        out->anon_collision_overflow = 1;
        out->anon_uncertain = 1;
    }
}

static void mse_ior_record_overflow_unique(
    mse_ioreport_snapshot_t *out,
    mse_ioreport_budget_state_t *bstate,
    uint64_t id_hash,
    int is_anon
) {
    for (int i = 0; i < bstate->rejected_count; i++) {
        if (bstate->rejected_hashes[i] == id_hash) {
            if (is_anon && bstate->rejected_is_anon[i]) {
                mse_ior_record_anon_collision(out, id_hash);
            }
            return;
        }
    }
    if (bstate->rejected_count < MSE_MAX_IOREPORT_REJECTED) {
        int idx = bstate->rejected_count++;
        bstate->rejected_hashes[idx] = id_hash;
        bstate->rejected_is_anon[idx] = is_anon ? 1 : 0;
        out->energy_overflow++;
    } else {
        /* Tracking table saturated: stop incrementing so energy_overflow remains an exact
         * lower bound of provably distinct rejected IDs rather than counting duplicates. */
        out->energy_overflow_saturated = 1;
        if (is_anon) {
            out->anon_uncertain = 1;
        }
    }
}

int mse_ioreport_append_energy_record(
    mse_ioreport_snapshot_t *out,
    mse_ioreport_budget_state_t *bstate,
    uint64_t driver_id,
    uint64_t channel_id,
    uint64_t id_hash,
    const char *subgroup,
    const char *channel,
    const char *unit,
    int64_t raw
) {
    if (out == NULL || bstate == NULL || channel == NULL || unit == NULL) {
        return 0;
    }
    if (strcmp(unit, "nJ") != 0 && strcmp(unit, "uJ") != 0 &&
        strcmp(unit, "mJ") != 0 && strcmp(unit, "J") != 0) {
        return 0;
    }
    if (id_hash == 0) {
        id_hash = mse_ioreport_channel_hash(driver_id, channel_id, subgroup, channel, unit);
    }

    const int is_anon = (driver_id == 0 && channel_id == 0);
    int proven_anon_collision = 0;

    /* Detect anonymous (0,0) identity collisions BEFORE value filtering so negative, zero,
     * and positive colliding records in any arrival order are always caught (R15, R15a). */
    if (is_anon) {
        int seen_before = 0;
        for (int i = 0; i < bstate->anon_seen_count; i++) {
            if (bstate->anon_seen_hashes[i] == id_hash) {
                seen_before = 1;
                break;
            }
        }
        if (seen_before) {
            proven_anon_collision = 1;
            mse_ior_record_anon_collision(out, id_hash);
            for (int i = 0; i < out->energy_count; i++) {
                if (out->energy[i].id_hash == id_hash &&
                    out->energy[i].driver_id == 0 && out->energy[i].channel_id == 0) {
                    out->energy[i].ambiguous = 1;
                }
            }
        } else if (bstate->anon_seen_count < MSE_MAX_IOREPORT_RESETS) {
            bstate->anon_seen_hashes[bstate->anon_seen_count++] = id_hash;
        } else {
            out->anon_uncertain = 1;
        }
    }

    /* Record unique zero observations without consuming positive capacity; signal overflow
     * if >MSE_MAX_IOREPORT_RESETS unique zeros occur so Go invalidates uncertain baselines.
     * Negative values never enter energy[] or reset_hashes[] (already checked for anon collision above). */
    if (raw <= 0) {
        if (raw == 0) {
            for (int i = 0; i < out->reset_count; i++) {
                if (out->reset_hashes[i] == id_hash) {
                    if (is_anon && bstate->reset_is_anon[i]) {
                        mse_ior_record_anon_collision(out, id_hash);
                    }
                    return 0;
                }
            }
            if (out->reset_count < MSE_MAX_IOREPORT_RESETS) {
                int ridx = out->reset_count++;
                out->reset_hashes[ridx] = id_hash;
                bstate->reset_is_anon[ridx] = is_anon ? 1 : 0;
            } else {
                out->reset_overflow = 1;
                if (is_anon) {
                    out->anon_uncertain = 1;
                }
            }
            if (is_anon && out->reset_overflow != 0) {
                out->anon_uncertain = 1;
            }
        }
        return 0;
    }

    /* Deduplicate retained records by stable source identity BEFORE budgeting.
     * Proven anonymous (0,0) collisions are recorded in anon_collision_hashes so Go persists
     * suppression across scrapes even when reset_overflow also occurs in the same frame. */
    for (int i = 0; i < out->energy_count; i++) {
        if (out->energy[i].id_hash == id_hash) {
            if (is_anon && out->energy[i].driver_id == 0 && out->energy[i].channel_id == 0) {
                out->energy[i].ambiguous = 1;
                mse_ior_record_anon_collision(out, id_hash);
            }
            return 0;
        }
    }

    if (is_anon) {
        for (int i = 0; i < out->reset_count; i++) {
            if (out->reset_hashes[i] == id_hash && bstate->reset_is_anon[i]) {
                proven_anon_collision = 1;
                mse_ior_record_anon_collision(out, id_hash);
                break;
            }
        }
        for (int i = 0; i < bstate->rejected_count; i++) {
            if (bstate->rejected_hashes[i] == id_hash && bstate->rejected_is_anon[i]) {
                proven_anon_collision = 1;
                mse_ior_record_anon_collision(out, id_hash);
                break;
            }
        }
        if (out->reset_overflow != 0) {
            out->anon_uncertain = 1;
        }
    }

    const int non_agg_limit = MSE_MAX_IOREPORT_ENERGY - MSE_IOREPORT_RESERVED_AGG;
    int agg_fam = mse_ior_aggregate_family(channel);

    if (out->energy_count >= MSE_MAX_IOREPORT_ENERGY) {
        mse_ior_record_overflow_unique(out, bstate, id_hash, is_anon);
        return 0;
    }
    if (agg_fam >= 0) {
        /* Aggregate families strictly use their per-family reserved quota (MSE_MAX_AGG_PER_FAMILY)
         * and never spill into detail slots regardless of arrival order. */
        if (bstate->agg_family_counts[agg_fam] >= MSE_MAX_AGG_PER_FAMILY) {
            mse_ior_record_overflow_unique(out, bstate, id_hash, is_anon);
            return 0;
        }
    } else if (bstate->non_agg_used >= non_agg_limit) {
        mse_ior_record_overflow_unique(out, bstate, id_hash, is_anon);
        return 0;
    }

    mse_ioreport_energy_t *dst = &out->energy[out->energy_count++];
    if (agg_fam >= 0) {
        bstate->agg_family_counts[agg_fam]++;
    } else {
        bstate->non_agg_used++;
    }
    memset(dst, 0, sizeof(*dst));
    dst->driver_id = driver_id;
    dst->channel_id = channel_id;
    dst->id_hash = id_hash;
    dst->ambiguous = (proven_anon_collision || (is_anon && out->reset_overflow != 0)) ? 1 : 0;
    if (subgroup != NULL) {
        strncpy(dst->subgroup, subgroup, sizeof(dst->subgroup) - 1);
    }
    strncpy(dst->channel, channel, sizeof(dst->channel) - 1);
    strncpy(dst->unit, unit, sizeof(dst->unit) - 1);
    dst->raw_value = raw;
    dst->value_joules = mse_unit_to_joules(raw, unit);
    return 1;
}

void mse_ioreport_finalize_energy_snapshot(mse_ioreport_snapshot_t *out) {
    if (out == NULL) {
        return;
    }
    /* When reset_hashes overflowed, an anonymous (0,0) zero-reset could have been evicted
     * regardless of whether zero arrived before or after positive; mark all anonymous (0,0)
     * entries ambiguous AND flag anon_uncertain so Go halts anonymous power derivation. */
    if (out->reset_overflow != 0) {
        for (int i = 0; i < out->energy_count; i++) {
            if (out->energy[i].driver_id == 0 && out->energy[i].channel_id == 0) {
                out->energy[i].ambiguous = 1;
                out->anon_uncertain = 1;
            }
        }
    }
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
            mse_ioreport_budget_state_t *bstate = (mse_ioreport_budget_state_t *)calloc(1, sizeof(*bstate));
            if (bstate != NULL) {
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
                    if (!mse_ior_copy_cfstr(nm, nbuf, sizeof(nbuf), NULL) ||
                        !mse_ior_copy_cfstr(un, ubuf, sizeof(ubuf), NULL)) {
                        return 0;
                    }
                    int64_t raw = h->get_simple(item, 0);
                    CFStringRef sg = h->get_subgroup ? h->get_subgroup(item) : NULL;
                    char sbuf[64] = {0};
                    if (sg != NULL) {
                        mse_ior_copy_cfstr(sg, sbuf, sizeof(sbuf), NULL);
                    }
                    uint64_t drv_id = h->get_driver_id ? h->get_driver_id(item) : 0;
                    uint64_t ch_id  = h->get_channel_id ? h->get_channel_id(item) : 0;
                    /* Hash full untruncated CFStrings combined with driver/channel IDs. */
                    uint64_t full_hash = mse_ior_cf_channel_hash(drv_id, ch_id, sg, nm, un);
                    mse_ioreport_append_energy_record(
                        out, bstate, drv_id, ch_id, full_hash,
                        sbuf, nbuf, ubuf, raw
                    );
                    return 0;
                });
                mse_ioreport_finalize_energy_snapshot(out);
                free(bstate);
            }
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
                    if (cnt > 0 && cnt <= 64) {
                        uint64_t ticks = 0;
                        uint64_t layout_hash = 14695981039346656037ULL;
                        layout_hash = mse_fnv1a64_bytes(layout_hash, &cnt, sizeof(cnt));
                        int clamp_states = 0;
                        int invalid = 0;

                        /* Every state must be non-truncated, recognized (either verified clamp or
                         * known non-clamp), and carry non-negative residency; otherwise suppress CLTM. */
                        for (int32_t i = 0; i < cnt; i++) {
                            CFStringRef st_nm = h->get_state_name(item, i);
                            char st_buf[64] = {0};
                            int st_trunc = 0;
                            if (st_nm == NULL || !mse_ior_copy_cfstr(st_nm, st_buf, sizeof(st_buf), &st_trunc) || st_trunc) {
                                invalid = 1;
                                break;
                            }
                            int cls = mse_ioreport_classify_cltm_state(st_buf);
                            if (cls < 0) {
                                invalid = 1;
                                break;
                            }
                            int64_t res = h->get_residency(item, i);
                            if (res < 0) {
                                invalid = 1;
                                break;
                            }
                            layout_hash = mse_fnv1a64_str(layout_hash, st_buf);
                            if (cls == 1) {
                                clamp_states++;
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

    if (!out->energy_sample_ok && !out->gpu_sample_ok) {
        return -1;
    }
    return 0;
}
