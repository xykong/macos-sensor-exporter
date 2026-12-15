#ifndef MSE_BATTERY_DARWIN_H
#define MSE_BATTERY_DARWIN_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct {
    int      present;
    int      external_connected;
    int      is_charging;
    int      fully_charged;
    uint64_t cycle_count;
    uint64_t design_cycle_count;
    double   raw_max_cap_mah;
    double   design_cap_mah;
    double   current_cap_mah;
    double   temp_celsius;
    double   power_watts;
    double   adapter_watts;
    double   adapter_volts;
    double   adapter_amps;
    int      has_temp;
    int      has_adapter;
} mse_battery_t;

int mse_battery_collect(mse_battery_t *out);

#ifdef __cplusplus
}
#endif

#endif /* MSE_BATTERY_DARWIN_H */
