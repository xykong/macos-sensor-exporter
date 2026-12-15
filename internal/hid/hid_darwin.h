#ifndef MSE_HID_DARWIN_H
#define MSE_HID_DARWIN_H

#include <stdint.h>
#include <CoreFoundation/CoreFoundation.h>

#ifdef __cplusplus
extern "C" {
#endif

#define MSE_MAX_HID_READINGS 512

typedef enum {
    MSE_HID_CAT_CURRENT = 1,
    MSE_HID_CAT_VOLTAGE = 2,
    MSE_HID_CAT_TEMP    = 3
} mse_hid_category_t;

typedef struct {
    mse_hid_category_t category;
    uint64_t           service_id;
    char               name[128];
    double             value;
} mse_hid_reading_t;

typedef struct {
    int                client_ok;
    int                enum_ok;
    int                service_count;
    int                reading_count;
    int                truncated;
    mse_hid_reading_t *readings;
} mse_hid_snapshot_t;

/* Queries HID current, voltage, and thermal sensors using a single
 * IOHIDEventSystemClientRef, releasing all CoreFoundation/IOKit resources
 * before returning. Caller must release snap->readings via mse_hid_snapshot_free. */
mse_hid_snapshot_t mse_hid_collect_all(void);
void mse_hid_snapshot_free(mse_hid_snapshot_t *snap);

#ifdef __cplusplus
}
#endif

#endif /* MSE_HID_DARWIN_H */
