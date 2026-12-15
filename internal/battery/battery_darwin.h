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

    int      has_external_connected;
    int      has_is_charging;
    int      has_fully_charged;
    int      has_cycle_count;
    int      has_design_cycle_count;
    int      has_raw_max_cap;
    int      has_design_cap;
    int      has_current_cap;
    int      has_temp;
    int      has_power;
    int      has_adapter;
    int      has_adapter_watts;
    int      has_adapter_volts;
    int      has_adapter_amps;
} mse_battery_t;

int mse_battery_collect(mse_battery_t *out);
int mse_battery_decode_pack_temp_c(int64_t raw_centi_c, double *out_celsius);
int mse_battery_decode_parent_temp_c(int64_t raw_deci_k, double *out_celsius);

#ifdef __cplusplus
}
#endif

#endif /* MSE_BATTERY_DARWIN_H */
