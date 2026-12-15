#include "battery_darwin.h"

#include <string.h>
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>

static int mse_bdict_bool(CFDictionaryRef d, CFStringRef k) {
    CFTypeRef v = CFDictionaryGetValue(d, k);
    if (v != NULL && CFGetTypeID(v) == CFBooleanGetTypeID()) {
        return CFBooleanGetValue((CFBooleanRef)v) ? 1 : 0;
    }
    return 0;
}

static int mse_bdict_i64(CFDictionaryRef d, CFStringRef k, int64_t *out) {
    CFTypeRef v = CFDictionaryGetValue(d, k);
    if (v != NULL && CFGetTypeID(v) == CFNumberGetTypeID()) {
        return CFNumberGetValue((CFNumberRef)v, kCFNumberSInt64Type, out) ? 1 : 0;
    }
    return 0;
}

int mse_battery_collect(mse_battery_t *out) {
    if (out == NULL) {
        return -1;
    }
    memset(out, 0, sizeof(*out));

    CFMutableDictionaryRef match = IOServiceMatching("AppleSmartBattery");
    if (match == NULL) {
        return 0;
    }

    io_service_t svc = IOServiceGetMatchingService(kIOMainPortDefault, match);
    if (svc == IO_OBJECT_NULL) {
        /* Desktop Macs (Mac Studio, Mac Pro, Mac mini) have no AppleSmartBattery. */
        return 0;
    }

    CFMutableDictionaryRef props = NULL;
    kern_return_t kr = IORegistryEntryCreateCFProperties(svc, &props, kCFAllocatorDefault, 0);
    IOObjectRelease(svc);
    if (kr != KERN_SUCCESS || props == NULL) {
        return 0;
    }

    int64_t installed = 1;
    if (mse_bdict_i64(props, CFSTR("BatteryInstalled"), &installed) && installed == 0) {
        CFRelease(props);
        return 0;
    }
    CFTypeRef inst_bool = CFDictionaryGetValue(props, CFSTR("BatteryInstalled"));
    if (inst_bool != NULL && CFGetTypeID(inst_bool) == CFBooleanGetTypeID() && !CFBooleanGetValue((CFBooleanRef)inst_bool)) {
        CFRelease(props);
        return 0;
    }

    out->present = 1;
    out->external_connected = mse_bdict_bool(props, CFSTR("ExternalConnected"));
    out->is_charging = mse_bdict_bool(props, CFSTR("IsCharging"));
    out->fully_charged = mse_bdict_bool(props, CFSTR("FullyCharged"));

    int64_t iv = 0;
    if (mse_bdict_i64(props, CFSTR("CycleCount"), &iv) && iv >= 0) {
        out->cycle_count = (uint64_t)iv;
    }
    if (mse_bdict_i64(props, CFSTR("DesignCycleCount9C"), &iv) && iv > 0) {
        out->design_cycle_count = (uint64_t)iv;
    }
    if (mse_bdict_i64(props, CFSTR("AppleRawMaxCapacity"), &iv) && iv > 0) {
        out->raw_max_cap_mah = (double)iv;
    } else if (mse_bdict_i64(props, CFSTR("NominalChargeCapacity"), &iv) && iv > 0) {
        out->raw_max_cap_mah = (double)iv;
    }
    if (mse_bdict_i64(props, CFSTR("DesignCapacity"), &iv) && iv > 0) {
        out->design_cap_mah = (double)iv;
    }
    if (mse_bdict_i64(props, CFSTR("AppleRawCurrentCapacity"), &iv) && iv >= 0) {
        out->current_cap_mah = (double)iv;
    }

    /* Fallback to nested BatteryData dictionary if top-level keys are absent. */
    CFTypeRef bdata_ref = CFDictionaryGetValue(props, CFSTR("BatteryData"));
    if (bdata_ref != NULL && CFGetTypeID(bdata_ref) == CFDictionaryGetTypeID()) {
        CFDictionaryRef bdata = (CFDictionaryRef)bdata_ref;
        if (out->design_cap_mah == 0 && mse_bdict_i64(bdata, CFSTR("DesignCapacity"), &iv) && iv > 0) {
            out->design_cap_mah = (double)iv;
        }
        if (out->raw_max_cap_mah == 0 && mse_bdict_i64(bdata, CFSTR("AppleRawMaxCapacity"), &iv) && iv > 0) {
            out->raw_max_cap_mah = (double)iv;
        }
        if (out->current_cap_mah == 0 && mse_bdict_i64(bdata, CFSTR("AppleRawCurrentCapacity"), &iv) && iv >= 0) {
            out->current_cap_mah = (double)iv;
        }
    }

    /* AppleSmartBattery Temperature is reported in centi-Kelvin (e.g. 3051 -> 31.95 C). */
    if (mse_bdict_i64(props, CFSTR("Temperature"), &iv) && iv > 2000 && iv < 4500) {
        out->temp_celsius = ((double)iv / 100.0) - 273.15;
        out->has_temp = 1;
    }

    int64_t mv = 0, ma = 0;
    if (mse_bdict_i64(props, CFSTR("Voltage"), &mv) && mse_bdict_i64(props, CFSTR("InstantAmperage"), &ma)) {
        double w = ((double)mv * (double)ma) / 1000000.0;
        out->power_watts = w < 0 ? -w : w;
    }

    CFTypeRef adap_ref = CFDictionaryGetValue(props, CFSTR("AdapterDetails"));
    if (adap_ref != NULL && CFGetTypeID(adap_ref) == CFDictionaryGetTypeID()) {
        CFDictionaryRef adap = (CFDictionaryRef)adap_ref;
        int64_t watts = 0, volts_mv = 0, cur_ma = 0;
        if (mse_bdict_i64(adap, CFSTR("Watts"), &watts) && watts > 0) {
            out->adapter_watts = (double)watts;
            out->has_adapter = 1;
        }
        if (mse_bdict_i64(adap, CFSTR("AdapterVoltage"), &volts_mv) && volts_mv > 0) {
            out->adapter_volts = (double)volts_mv / 1000.0;
        }
        if (mse_bdict_i64(adap, CFSTR("Current"), &cur_ma) && cur_ma > 0) {
            out->adapter_amps = (double)cur_ma / 1000.0;
        }
    }

    CFRelease(props);
    return 0;
}
