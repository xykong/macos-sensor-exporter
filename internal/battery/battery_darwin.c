#include "battery_darwin.h"

#include <string.h>
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>

static int mse_bdict_bool(CFDictionaryRef d, CFStringRef k, int *out) {
    if (d == NULL || k == NULL || out == NULL) {
        return 0;
    }
    CFTypeRef v = CFDictionaryGetValue(d, k);
    if (v != NULL && CFGetTypeID(v) == CFBooleanGetTypeID()) {
        *out = CFBooleanGetValue((CFBooleanRef)v) ? 1 : 0;
        return 1;
    }
    return 0;
}

static int mse_bdict_i64(CFDictionaryRef d, CFStringRef k, int64_t *out) {
    if (d == NULL || k == NULL || out == NULL) {
        return 0;
    }
    CFTypeRef v = CFDictionaryGetValue(d, k);
    if (v != NULL && CFGetTypeID(v) == CFNumberGetTypeID()) {
        return CFNumberGetValue((CFNumberRef)v, kCFNumberSInt64Type, out) ? 1 : 0;
    }
    return 0;
}

int mse_battery_decode_pack_temp_c(int64_t raw_centi_c, double *out_celsius) {
    if (out_celsius == NULL) {
        return 0;
    }
    double c = (double)raw_centi_c / 100.0;
    if (c >= 0.0 && c <= 95.0) {
        *out_celsius = c;
        return 1;
    }
    return 0;
}

int mse_battery_decode_parent_temp_c(int64_t raw_deci_k, double *out_celsius) {
    if (out_celsius == NULL || raw_deci_k < 2731 || raw_deci_k > 3681) {
        return 0;
    }
    double c = ((double)raw_deci_k / 10.0) - 273.15;
    if (c >= 0.0 && c <= 95.0) {
        *out_celsius = c;
        return 1;
    }
    return 0;
}

/* Reads AppleSmartBatteryPack child's BatteryData.Temperature (centi-Celsius on Apple Silicon). */
static int mse_read_pack_temp_celsius(io_service_t parent, double *out_celsius) {
    io_iterator_t iter = IO_OBJECT_NULL;
    if (IORegistryEntryGetChildIterator(parent, kIOServicePlane, &iter) != KERN_SUCCESS) {
        return 0;
    }
    int found = 0;
    io_registry_entry_t child = IO_OBJECT_NULL;
    while ((child = IOIteratorNext(iter)) != IO_OBJECT_NULL) {
        if (IOObjectConformsTo(child, "AppleSmartBatteryPack")) {
            CFTypeRef bd_ref = IORegistryEntryCreateCFProperty(child, CFSTR("BatteryData"), kCFAllocatorDefault, 0);
            if (bd_ref != NULL) {
                if (CFGetTypeID(bd_ref) == CFDictionaryGetTypeID()) {
                    int64_t raw = 0;
                    if (mse_bdict_i64((CFDictionaryRef)bd_ref, CFSTR("Temperature"), &raw) ||
                        mse_bdict_i64((CFDictionaryRef)bd_ref, CFSTR("VirtualTemperature"), &raw)) {
                        if (mse_battery_decode_pack_temp_c(raw, out_celsius)) {
                            found = 1;
                        }
                    }
                }
                CFRelease(bd_ref);
            }
            IOObjectRelease(child);
            if (found) {
                break;
            }
            continue;
        }
        IOObjectRelease(child);
    }
    IOObjectRelease(iter);
    return found;
}

int mse_battery_collect(mse_battery_t *out) {
    if (out == NULL) {
        return -1;
    }
    memset(out, 0, sizeof(*out));

    CFMutableDictionaryRef match = IOServiceMatching("AppleSmartBattery");
    if (match == NULL) {
        return -1;
    }

    io_service_t svc = IOServiceGetMatchingService(kIOMainPortDefault, match);
    if (svc == IO_OBJECT_NULL) {
        /* Desktop Macs (Mac Studio, Mac Pro, Mac mini) have no AppleSmartBattery. */
        return 0;
    }

    CFMutableDictionaryRef props = NULL;
    kern_return_t kr = IORegistryEntryCreateCFProperties(svc, &props, kCFAllocatorDefault, 0);
    if (kr != KERN_SUCCESS || props == NULL) {
        IOObjectRelease(svc);
        return -1;
    }

    int installed_bool = 1;
    int64_t installed_int = 1;
    if ((mse_bdict_bool(props, CFSTR("BatteryInstalled"), &installed_bool) && installed_bool == 0) ||
        (mse_bdict_i64(props, CFSTR("BatteryInstalled"), &installed_int) && installed_int == 0)) {
        CFRelease(props);
        IOObjectRelease(svc);
        return 0;
    }

    out->present = 1;
    out->has_external_connected = mse_bdict_bool(props, CFSTR("ExternalConnected"), &out->external_connected);
    out->has_is_charging = mse_bdict_bool(props, CFSTR("IsCharging"), &out->is_charging);
    out->has_fully_charged = mse_bdict_bool(props, CFSTR("FullyCharged"), &out->fully_charged);

    int64_t iv = 0;
    if (mse_bdict_i64(props, CFSTR("CycleCount"), &iv) && iv >= 0) {
        out->cycle_count = (uint64_t)iv;
        out->has_cycle_count = 1;
    }
    if (mse_bdict_i64(props, CFSTR("DesignCycleCount9C"), &iv) && iv > 0) {
        out->design_cycle_count = (uint64_t)iv;
        out->has_design_cycle_count = 1;
    }
    if (mse_bdict_i64(props, CFSTR("AppleRawMaxCapacity"), &iv) && iv > 0) {
        out->raw_max_cap_mah = (double)iv;
        out->has_raw_max_cap = 1;
    } else if (mse_bdict_i64(props, CFSTR("NominalChargeCapacity"), &iv) && iv > 0) {
        out->raw_max_cap_mah = (double)iv;
        out->has_raw_max_cap = 1;
    }
    if (mse_bdict_i64(props, CFSTR("DesignCapacity"), &iv) && iv > 0) {
        out->design_cap_mah = (double)iv;
        out->has_design_cap = 1;
    }
    if (mse_bdict_i64(props, CFSTR("AppleRawCurrentCapacity"), &iv) && iv >= 0) {
        out->current_cap_mah = (double)iv;
        out->has_current_cap = 1;
    }

    /* Fallback to nested BatteryData dictionary if top-level keys are absent. */
    CFTypeRef bdata_ref = CFDictionaryGetValue(props, CFSTR("BatteryData"));
    if (bdata_ref != NULL && CFGetTypeID(bdata_ref) == CFDictionaryGetTypeID()) {
        CFDictionaryRef bdata = (CFDictionaryRef)bdata_ref;
        if (!out->has_design_cap && mse_bdict_i64(bdata, CFSTR("DesignCapacity"), &iv) && iv > 0) {
            out->design_cap_mah = (double)iv;
            out->has_design_cap = 1;
        }
        if (!out->has_raw_max_cap && mse_bdict_i64(bdata, CFSTR("AppleRawMaxCapacity"), &iv) && iv > 0) {
            out->raw_max_cap_mah = (double)iv;
            out->has_raw_max_cap = 1;
        }
        if (!out->has_current_cap && mse_bdict_i64(bdata, CFSTR("AppleRawCurrentCapacity"), &iv) && iv >= 0) {
            out->current_cap_mah = (double)iv;
            out->has_current_cap = 1;
        }
    }

    /* Battery temperature:
     * 1. Prefer AppleSmartBatteryPack.BatteryData.Temperature (centi-Celsius, e.g. 3600 -> 36.00 C).
     * 2. Fallback to top-level AppleSmartBattery.Temperature (deci-Kelvin, e.g. 3051 -> 31.95 C). */
    double temp_c = 0.0;
    if (mse_read_pack_temp_celsius(svc, &temp_c)) {
        out->temp_celsius = temp_c;
        out->has_temp = 1;
    } else if (mse_bdict_i64(props, CFSTR("Temperature"), &iv) && mse_battery_decode_parent_temp_c(iv, &temp_c)) {
        out->temp_celsius = temp_c;
        out->has_temp = 1;
    }

    int64_t mv = 0, ma = 0;
    if (mse_bdict_i64(props, CFSTR("Voltage"), &mv) && mse_bdict_i64(props, CFSTR("InstantAmperage"), &ma)) {
        double w = ((double)mv * (double)ma) / 1000000.0;
        out->power_watts = w < 0 ? -w : w;
        out->has_power = 1;
    }

    CFTypeRef adap_ref = CFDictionaryGetValue(props, CFSTR("AdapterDetails"));
    if (adap_ref != NULL && CFGetTypeID(adap_ref) == CFDictionaryGetTypeID()) {
        CFDictionaryRef adap = (CFDictionaryRef)adap_ref;
        int64_t watts = 0, volts_mv = 0, cur_ma = 0;
        if (mse_bdict_i64(adap, CFSTR("Watts"), &watts) && watts > 0) {
            out->adapter_watts = (double)watts;
            out->has_adapter_watts = 1;
        }
        if (mse_bdict_i64(adap, CFSTR("AdapterVoltage"), &volts_mv) && volts_mv > 0) {
            out->adapter_volts = (double)volts_mv / 1000.0;
            out->has_adapter_volts = 1;
        }
        if (mse_bdict_i64(adap, CFSTR("Current"), &cur_ma) && cur_ma > 0) {
            out->adapter_amps = (double)cur_ma / 1000.0;
            out->has_adapter_amps = 1;
        }
        out->has_adapter = out->has_adapter_watts || out->has_adapter_volts || out->has_adapter_amps;
    }

    CFRelease(props);
    IOObjectRelease(svc);
    return 0;
}
