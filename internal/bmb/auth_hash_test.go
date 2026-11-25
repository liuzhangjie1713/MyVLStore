package bmb

import (
	"testing"

	"VLStore/internal/digest"
)

func TestBatchSHA256Selection(t *testing.T) {
	for _, tc := range []struct {
		name       string
		algorithm  Algorithm
		rows, size int
		want       bool
	}{
		{"short", SHA256, 512, 128, digest.BatchSHA256Available()},
		{"small", SHA256, 511, 128, false},
		{"wide", SHA256, 512, 129, false},
		{"blake3", BLAKE3, 512, 128, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := make([]byte, tc.size)
			rows := make([]Record, tc.rows)
			for i := range rows {
				rows[i] = Record{Key: KeyFromUint64(uint64(i + 1)), Value: body}
			}
			var prepared PreparedBatch
			prepared.ResetBorrowed(rows, tc.algorithm)
			prepared.EnableAuthentication(1)
			prepared.Hash(1)
			if got := prepared.batchSHA256; got != tc.want {
				t.Fatalf("write selected SIMD = %t, want %t", got, tc.want)
			}
			if got := batchSHA256ForRows(tc.algorithm, rows); got != tc.want {
				t.Fatalf("verification selected SIMD = %t, want %t", got, tc.want)
			}
		})
	}
}
