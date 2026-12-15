#ifndef MSE_STORAGE_DARWIN_H
#define MSE_STORAGE_DARWIN_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

#define MSE_MAX_STORAGE_DEVICES 16

typedef struct {
    char     device[64];
    char     model[128];

    int      has_io_stats;
    uint64_t bytes_read;
    uint64_t bytes_written;
    uint64_t ops_read;
    uint64_t ops_written;
    uint64_t errors_read;
    uint64_t errors_written;
    uint64_t retries_read;
    uint64_t retries_written;

    int      has_smart;
    double   temp_celsius;
    double   avail_spare_ratio;
    double   spare_thresh_ratio;
    double   pct_used_ratio;
    uint8_t  critical_warning;
    uint64_t media_errors;
    double   smart_bytes_written;
    double   smart_bytes_read;
    uint64_t power_on_hours;
    uint64_t unsafe_shutdowns;
} mse_storage_device_t;

int mse_storage_collect(mse_storage_device_t out[MSE_MAX_STORAGE_DEVICES]);

#ifdef __cplusplus
}
#endif

#endif /* MSE_STORAGE_DARWIN_H */
