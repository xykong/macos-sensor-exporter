//go:build darwin

package smc

import "testing"

func TestSMCReplySizeValidationBoundary(t *testing.T) {
	// sizeof(mse_smc_param_t) == 80; offsetof(result) == 40; offsetof(bytes) == 48.
	tests := []struct {
		name      string
		outSize   uintptr
		result    uint8
		reqSize   uint32
		isRead    bool
		wantValid bool
	}{
		{"short_before_result", 40, 0, 4, true, false},
		{"header_only_nonzero_result_ok", 41, 0x84, 4, true, true},
		{"short_read_bytes_missing_payload", 48, 0, 4, true, false},
		{"short_read_bytes_partial_payload", 51, 0, 4, true, false},
		{"exact_read_bytes_4_ok", 52, 0, 4, true, true},
		{"full_struct_ok", 80, 0, 4, true, true},
		{"oversized_reply_rejected", 81, 0, 4, true, false},
		{"read_bytes_zero_req_rejected", 80, 0, 0, true, false},
		{"read_bytes_oversized_req_rejected", 80, 0, 33, true, false},
		{"read_info_header_ok", 41, 0, 0, false, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := validateSMCReplySize(tc.outSize, tc.result, tc.reqSize, tc.isRead)
			if got != tc.wantValid {
				t.Fatalf("validateSMCReplySize(out=%d, res=%d, req=%d, isRead=%v) = %v, want %v",
					tc.outSize, tc.result, tc.reqSize, tc.isRead, got, tc.wantValid)
			}
		})
	}
}
