#ifndef MSE_IOREPORT_DARWIN_H
#define MSE_IOREPORT_DARWIN_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

#define MSE_MAX_IOREPORT_ENERGY      512
#define MSE_IOREPORT_RESERVED_AGG    64

typedef struct {
    char    subgroup[64];
    char    channel[96];
    char    unit[32];
    double  value_joules;
    int64_t raw_value;
} mse_ioreport_energy_t;

typedef struct {
    int                   energy_subscribed;
    int                   energy_sample_ok;
    int                   energy_count;
    uint32_t              energy_overflow;
    mse_ioreport_energy_t energy[MSE_MAX_IOREPORT_ENERGY];

    int      gpu_subscribed;
    int      gpu_sample_ok;
    int      has_uv_warn_instances;
    int      has_uv_warn_active;
    int      has_cltm;
    uint64_t uv_warn_instances;
    uint64_t uv_warn_active;
    int      cltm_states_count;
    uint64_t cltm_throttled_ticks;
} mse_ioreport_snapshot_t;

typedef struct mse_ioreport_handle mse_ioreport_handle_t;

mse_ioreport_handle_t *mse_ioreport_open(void);
void mse_ioreport_close(mse_ioreport_handle_t *h);
int mse_ioreport_sample(mse_ioreport_handle_t *h, mse_ioreport_snapshot_t *out);

/* Appends one energy record using the exact production filtering and aggregate-reservation
 * rules; exposed for deterministic overflow/priority replay tests. */
int mse_ioreport_append_energy_record(
    mse_ioreport_snapshot_t *out,
    int *non_agg_used,
    const char *subgroup,
    const char *channel,
    const char *unit,
    int64_t raw
);

#ifdef __cplusplus
}
#endif

#endif /* MSE_IOREPORT_DARWIN_H */
