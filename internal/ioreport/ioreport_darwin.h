#ifndef MSE_IOREPORT_DARWIN_H
#define MSE_IOREPORT_DARWIN_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

#define MSE_MAX_IOREPORT_ENERGY      512
#define MSE_IOREPORT_RESERVED_AGG    64
#define MSE_MAX_IOREPORT_RESETS      512
#define MSE_MAX_IOREPORT_REJECTED    512
#define MSE_MAX_AGG_PER_FAMILY       4

typedef struct {
    uint64_t driver_id;
    uint64_t channel_id;
    uint64_t id_hash;
    int      ambiguous;
    char     subgroup[64];
    char     channel[96];
    char     unit[32];
    double   value_joules;
    int64_t  raw_value;
} mse_ioreport_energy_t;

typedef struct {
    int                   energy_subscribed;
    int                   energy_sample_ok;
    int                   energy_count;
    uint32_t              energy_overflow;
    int                   energy_overflow_saturated;
    mse_ioreport_energy_t energy[MSE_MAX_IOREPORT_ENERGY];

    int                   reset_count;
    int                   reset_overflow;
    uint64_t              reset_hashes[MSE_MAX_IOREPORT_RESETS];

    int                   anon_collision_count;
    int                   anon_collision_overflow;
    int                   anon_uncertain;
    uint64_t              anon_collision_hashes[MSE_MAX_IOREPORT_RESETS];

    int      gpu_subscribed;
    int      gpu_sample_ok;
    int      has_uv_warn_instances;
    int      has_uv_warn_active;
    int      has_cltm;
    uint64_t uv_warn_instances;
    uint64_t uv_warn_active;
    int      cltm_states_count;
    int      cltm_clamp_states;
    uint64_t cltm_layout_hash;
    uint64_t cltm_throttled_ticks;
} mse_ioreport_snapshot_t;

typedef struct {
    int      non_agg_used;
    int      rejected_count;
    uint64_t rejected_hashes[MSE_MAX_IOREPORT_REJECTED];
    uint8_t  rejected_is_anon[MSE_MAX_IOREPORT_REJECTED];
    uint8_t  reset_is_anon[MSE_MAX_IOREPORT_RESETS];
    int      anon_seen_count;
    uint64_t anon_seen_hashes[MSE_MAX_IOREPORT_RESETS];
    int      agg_family_counts[16];
} mse_ioreport_budget_state_t;

typedef struct mse_ioreport_handle mse_ioreport_handle_t;

mse_ioreport_handle_t *mse_ioreport_open(void);
void mse_ioreport_close(mse_ioreport_handle_t *h);
void mse_ioreport_try_init_missing(mse_ioreport_handle_t *h);
void mse_ioreport_reopen_energy(mse_ioreport_handle_t *h);
void mse_ioreport_reopen_gpu(mse_ioreport_handle_t *h);
int mse_ioreport_sample(mse_ioreport_handle_t *h, mse_ioreport_snapshot_t *out);

/* Deterministic helpers exposed for unit testing C-layer CLTM and energy budget rules.
 * mse_ioreport_classify_cltm_state / _bytes return: 1 = verified clamp, 0 = known non-clamp, -1 = unknown/invalid. */
int mse_ioreport_classify_cltm_state(const char *state_name);
int mse_ioreport_classify_cltm_bytes(const char *buf, size_t len);
uint64_t mse_ioreport_channel_hash(
    uint64_t driver_id,
    uint64_t channel_id,
    const char *subgroup,
    const char *channel,
    const char *unit
);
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
);
void mse_ioreport_finalize_energy_snapshot(mse_ioreport_snapshot_t *out);

#ifdef __cplusplus
}
#endif

#endif /* MSE_IOREPORT_DARWIN_H */
