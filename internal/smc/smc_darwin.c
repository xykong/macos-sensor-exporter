#include "smc_darwin.h"

#include <stddef.h>
#include <string.h>

#define MSE_SMC_SELECTOR       2
#define MSE_SMC_CMD_READ_BYTES 5
#define MSE_SMC_CMD_READ_INDEX 8
#define MSE_SMC_CMD_READ_INFO  9

typedef struct {
    uint8_t  major;
    uint8_t  minor;
    uint8_t  build;
    uint8_t  reserved;
    uint16_t release;
} mse_smc_vers_t;

typedef struct {
    uint16_t version;
    uint16_t length;
    uint32_t cpu_plimit;
    uint32_t gpu_plimit;
    uint32_t mem_plimit;
} mse_smc_plimit_t;

typedef struct {
    uint32_t data_size;
    uint32_t data_type;
    uint8_t  data_attributes;
} mse_smc_keyinfo_t;

typedef struct {
    uint32_t          key;
    mse_smc_vers_t    vers;
    mse_smc_plimit_t  plimit;
    mse_smc_keyinfo_t key_info;
    uint8_t           result;
    uint8_t           status;
    uint8_t           data8;
    uint32_t          data32;
    uint8_t           bytes[32];
} mse_smc_param_t;

_Static_assert(sizeof(mse_smc_param_t) == 80, "AppleSMC struct ABI must be 80 bytes");

static uint32_t mse_pack_fourcc(const char key[4]) {
    return ((uint32_t)(uint8_t)key[0] << 24) |
           ((uint32_t)(uint8_t)key[1] << 16) |
           ((uint32_t)(uint8_t)key[2] << 8)  |
           ((uint32_t)(uint8_t)key[3]);
}

static void mse_unpack_fourcc(uint32_t v, char out[5]) {
    out[0] = (char)((v >> 24) & 0xFF);
    out[1] = (char)((v >> 16) & 0xFF);
    out[2] = (char)((v >> 8)  & 0xFF);
    out[3] = (char)(v & 0xFF);
    out[4] = '\0';
}

int mse_smc_validate_reply_size(size_t out_size, uint8_t smc_result, uint32_t requested_data_size, int is_read_bytes) {
    if (out_size > sizeof(mse_smc_param_t)) {
        return 0;
    }
    const size_t min_header = offsetof(mse_smc_param_t, result) + sizeof(uint8_t);
    if (out_size < min_header) {
        return 0;
    }
    if (smc_result != 0) {
        return 1;
    }
    if (is_read_bytes) {
        if (requested_data_size == 0 || requested_data_size > 32) {
            return 0;
        }
        const size_t min_payload = offsetof(mse_smc_param_t, bytes) + (size_t)requested_data_size;
        if (out_size < min_payload) {
            return 0;
        }
    }
    return 1;
}

static kern_return_t mse_smc_call(
    io_connect_t conn,
    const mse_smc_param_t *in_p,
    mse_smc_param_t *out_p,
    uint32_t requested_data_size,
    int is_read_bytes
) {
    size_t out_size = sizeof(*out_p);
    memset(out_p, 0, sizeof(*out_p));
    kern_return_t kr = IOConnectCallStructMethod(
        conn,
        MSE_SMC_SELECTOR,
        in_p,
        sizeof(*in_p),
        out_p,
        &out_size
    );
    if (kr != KERN_SUCCESS) {
        return kr;
    }
    /* Guard against short kernel replies leaving result or bytes zero-filled from memset. */
    if (!mse_smc_validate_reply_size(out_size, out_p->result, requested_data_size, is_read_bytes)) {
        return kIOReturnUnderrun;
    }
    return KERN_SUCCESS;
}

kern_return_t mse_smc_open(io_connect_t *out_conn) {
    if (out_conn == NULL) {
        return kIOReturnBadArgument;
    }
    *out_conn = IO_OBJECT_NULL;

    CFMutableDictionaryRef match = IOServiceMatching("AppleSMC");
    if (match == NULL) {
        return kIOReturnNoMemory;
    }
    io_service_t svc = IOServiceGetMatchingService(kIOMainPortDefault, match);
    if (svc == IO_OBJECT_NULL) {
        return kIOReturnNotFound;
    }
    kern_return_t kr = IOServiceOpen(svc, mach_task_self(), 0, out_conn);
    IOObjectRelease(svc);
    return kr;
}

kern_return_t mse_smc_close(io_connect_t conn) {
    if (conn == IO_OBJECT_NULL) {
        return KERN_SUCCESS;
    }
    return IOServiceClose(conn);
}

kern_return_t mse_smc_read_key_info(io_connect_t conn, const char key[4], mse_smc_key_meta_t *out_meta, uint8_t *out_smc_result) {
    if (key == NULL || out_meta == NULL) {
        return kIOReturnBadArgument;
    }
    memset(out_meta, 0, sizeof(*out_meta));
    if (out_smc_result != NULL) {
        *out_smc_result = 0;
    }

    mse_smc_param_t in_p;
    mse_smc_param_t out_p;
    memset(&in_p, 0, sizeof(in_p));
    in_p.key = mse_pack_fourcc(key);
    in_p.data8 = MSE_SMC_CMD_READ_INFO;

    kern_return_t kr = mse_smc_call(conn, &in_p, &out_p, 0, 0);
    if (kr != KERN_SUCCESS) {
        return kr;
    }
    if (out_smc_result != NULL) {
        *out_smc_result = out_p.result;
    }
    if (out_p.result != 0) {
        return KERN_SUCCESS;
    }

    memcpy(out_meta->key, key, 4);
    out_meta->key[4] = '\0';
    mse_unpack_fourcc(out_p.key_info.data_type, out_meta->data_type);
    out_meta->data_size = out_p.key_info.data_size;
    return KERN_SUCCESS;
}

kern_return_t mse_smc_read_bytes(io_connect_t conn, const char key[4], uint32_t data_size, mse_smc_value_t *out_val) {
    if (key == NULL || out_val == NULL || data_size == 0 || data_size > sizeof(out_val->bytes)) {
        return kIOReturnBadArgument;
    }
    memset(out_val, 0, sizeof(*out_val));

    mse_smc_param_t in_p;
    mse_smc_param_t out_p;
    memset(&in_p, 0, sizeof(in_p));
    in_p.key = mse_pack_fourcc(key);
    in_p.key_info.data_size = data_size;
    in_p.data8 = MSE_SMC_CMD_READ_BYTES;

    kern_return_t kr = mse_smc_call(conn, &in_p, &out_p, data_size, 1);
    if (kr != KERN_SUCCESS) {
        return kr;
    }
    out_val->smc_result = out_p.result;
    if (out_p.result != 0) {
        return KERN_SUCCESS;
    }

    out_val->data_size = data_size;
    memcpy(out_val->bytes, out_p.bytes, data_size);
    return KERN_SUCCESS;
}

kern_return_t mse_smc_read_key_count(io_connect_t conn, uint32_t *out_count) {
    if (out_count == NULL) {
        return kIOReturnBadArgument;
    }
    *out_count = 0;

    mse_smc_value_t val;
    kern_return_t kr = mse_smc_read_bytes(conn, "#KEY", 4, &val);
    if (kr != KERN_SUCCESS) {
        return kr;
    }
    if (val.smc_result != 0 || val.data_size != 4) {
        return kIOReturnError;
    }
    *out_count = ((uint32_t)val.bytes[0] << 24) |
                 ((uint32_t)val.bytes[1] << 16) |
                 ((uint32_t)val.bytes[2] << 8)  |
                 ((uint32_t)val.bytes[3]);
    return KERN_SUCCESS;
}

kern_return_t mse_smc_read_key_at_index(io_connect_t conn, uint32_t index, char out_key[5]) {
    if (out_key == NULL) {
        return kIOReturnBadArgument;
    }
    memset(out_key, 0, 5);

    mse_smc_param_t in_p;
    mse_smc_param_t out_p;
    memset(&in_p, 0, sizeof(in_p));
    in_p.data8 = MSE_SMC_CMD_READ_INDEX;
    in_p.data32 = index;

    kern_return_t kr = mse_smc_call(conn, &in_p, &out_p, 0, 0);
    if (kr != KERN_SUCCESS) {
        return kr;
    }
    if (out_p.result != 0) {
        /* 0x84 is AppleSMC kSMCKeyNotFound; distinguish from transport/busy error codes. */
        return out_p.result == 0x84 ? kIOReturnNotFound : kIOReturnError;
    }
    mse_unpack_fourcc(out_p.key, out_key);
    return KERN_SUCCESS;
}
