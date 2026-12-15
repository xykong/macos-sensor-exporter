#ifndef MSE_STORAGE_DARWIN_H
#define MSE_STORAGE_DARWIN_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

#define MSE_MAX_STORAGE_DEVICES 16

typedef struct {
    uint64_t registry_id;
    char     device[64];
    char     model[128];

    int      has_io_stats;
    int      has_bytes_read;
    int      has_bytes_written;
    int      has_ops_read;
    int      has_ops_written;
    int      has_errors_read;
    int      has_errors_written;
    int      has_retries_read;
    int      has_retries_written;
    uint64_t bytes_read;
    uint64_t bytes_written;
    uint64_t ops_read;
    uint64_t ops_written;
    uint64_t errors_read;
    uint64_t errors_written;
    uint64_t retries_read;
    uint64_t retries_written;

    int      has_smart;
    int      has_smart_temp;
    double   temp_celsius;
    double   avail_spare_ratio;
    double   spare_thresh_ratio;
    double   pct_used_ratio;
    uint8_t  critical_warning;
    double   media_errors;
    double   smart_bytes_written;
    double   smart_bytes_read;
    double   power_on_hours;
    double   unsafe_shutdowns;
} mse_storage_device_t;

int mse_storage_collect(mse_storage_device_t out[MSE_MAX_STORAGE_DEVICES], int *out_truncated);
double mse_storage_u128_to_double(uint64_t lo, uint64_t hi);
int mse_storage_kelvin_to_celsius(uint16_t kelvin, double *out_celsius);
int mse_storage_selftest_bounded_enum(int total_services, int *out_acquired, int *out_released, int *out_truncated);

#ifdef __cplusplus
}
#endif

#endif /* MSE_STORAGE_DARWIN_H */
