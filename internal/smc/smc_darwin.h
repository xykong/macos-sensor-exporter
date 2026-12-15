#ifndef MSE_SMC_DARWIN_H
#define MSE_SMC_DARWIN_H

#include <stddef.h>
#include <stdint.h>
#include <IOKit/IOKitLib.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct {
    char     key[5];
    char     data_type[5];
    uint32_t data_size;
} mse_smc_key_meta_t;

typedef struct {
    uint8_t  bytes[32];
    uint32_t data_size;
    uint8_t  smc_result;
} mse_smc_value_t;

kern_return_t mse_smc_open(io_connect_t *out_conn);
kern_return_t mse_smc_close(io_connect_t conn);
kern_return_t mse_smc_read_key_count(io_connect_t conn, uint32_t *out_count);
kern_return_t mse_smc_read_key_at_index(io_connect_t conn, uint32_t index, char out_key[5]);
kern_return_t mse_smc_read_key_info(io_connect_t conn, const char key[4], mse_smc_key_meta_t *out_meta, uint8_t *out_smc_result);
kern_return_t mse_smc_read_bytes(io_connect_t conn, const char key[4], uint32_t data_size, mse_smc_value_t *out_val);

/* Exposed for C-boundary reply size validation tests. */
int mse_smc_validate_reply_size(size_t out_size, uint8_t smc_result, uint32_t requested_data_size, int is_read_bytes);

#ifdef __cplusplus
}
#endif

#endif /* MSE_SMC_DARWIN_H */
