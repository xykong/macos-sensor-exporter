#ifndef MSE_IOREPORT_DARWIN_H
#define MSE_IOREPORT_DARWIN_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

#define MSE_MAX_IOREPORT_ENERGY 64

typedef struct {
    char   channel[96];
    char   unit[32];
    double value_joules;
    int64_t raw_value;
} mse_ioreport_energy_t;

typedef struct {
    int                   energy_count;
    mse_ioreport_energy_t energy[MSE_MAX_IOREPORT_ENERGY];

    int      has_throttle;
    uint64_t uv_warn_instances;
    uint64_t uv_warn_active;
    int      cltm_states_count;
    int      cltm_non_zero;
} mse_ioreport_snapshot_t;

typedef struct mse_ioreport_handle mse_ioreport_handle_t;

mse_ioreport_handle_t *mse_ioreport_open(void);
void mse_ioreport_close(mse_ioreport_handle_t *h);
int mse_ioreport_sample(mse_ioreport_handle_t *h, mse_ioreport_snapshot_t *out);

#ifdef __cplusplus
}
#endif

#endif /* MSE_IOREPORT_DARWIN_H */
