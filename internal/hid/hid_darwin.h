#ifndef MSE_HID_DARWIN_H
#define MSE_HID_DARWIN_H

#include <CoreFoundation/CoreFoundation.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct {
    char *currents;
    char *voltages;
    char *thermals;
    int   service_count;
} mse_hid_snapshot_t;

/* Queries HID current, voltage, and thermal sensors using a single
 * IOHIDEventSystemClientRef, releasing all CoreFoundation/IOKit resources
 * before returning. Caller must release strings via mse_hid_snapshot_free. */
mse_hid_snapshot_t mse_hid_collect_all(void);
void mse_hid_snapshot_free(mse_hid_snapshot_t *snap);

#ifdef __cplusplus
}
#endif

#endif /* MSE_HID_DARWIN_H */
