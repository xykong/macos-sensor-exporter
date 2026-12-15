#ifndef MSE_GPU_DARWIN_H
#define MSE_GPU_DARWIN_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

#define MSE_MAX_GPUS 8

typedef struct {
    uint64_t registry_id;
    char     model[128];
    double   device_util_pct;
    double   renderer_util_pct;
    double   tiler_util_pct;
    double   alloc_mem_bytes;
    double   in_use_mem_bytes;
    uint64_t recovery_count;
    int      has_device_util;
    int      has_renderer_util;
    int      has_tiler_util;
    int      has_alloc_mem;
    int      has_in_use_mem;
    int      has_recovery_count;
} mse_gpu_entry_t;

int mse_gpu_collect(mse_gpu_entry_t out[MSE_MAX_GPUS], int *out_truncated);

/* Exercises the exact bounded enumeration loop against N synthetic services to verify
 * 1:1 acquisition/release balance and truncation signaling at capacity+1. */
int mse_gpu_selftest_bounded_enum(int total_services, int *out_acquired, int *out_released, int *out_truncated);

#ifdef __cplusplus
}
#endif

#endif /* MSE_GPU_DARWIN_H */
