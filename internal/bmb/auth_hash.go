package bmb

import "VLStore/internal/digest"

const (
	sha256Lanes = digest.SHA256Lanes
	// On the measured AVX-512 host, short large batches amortized the cost of
	// SIMD. Small queries and those dominated by body hashes did not.
	minBatchSHA256Rows      = 512
	maxBatchSHA256BodyBytes = 128 // mean bytes per record
)

func batchSHA256Eligible(algorithm Algorithm, rows int) bool {
	return rows >= minBatchSHA256Rows && algorithm == SHA256 && digest.BatchSHA256Available()
}

func batchSHA256ForRows(algorithm Algorithm, rows []Record) bool {
	if !batchSHA256Eligible(algorithm, len(rows)) {
		return false
	}
	remaining := uint64(len(rows)) * maxBatchSHA256BodyBytes
	for _, row := range rows {
		if uint64(len(row.Value)) > remaining {
			return false
		}
		remaining -= uint64(len(row.Value))
	}
	return true
}

// sha256SlotHashes consumes complete groups of independent slot commitments.
func sha256SlotHashes(dst []Digest, headers []RecordHeader) {
	for i := 0; i < len(dst); i += sha256Lanes {
		digest.SHA256Slots((*[sha256Lanes]Digest)(dst[i:]), (*[sha256Lanes]RecordHeader)(headers[i:]))
	}
}

// The verifier can overwrite the first layer in place; the writer keeps it.
func sha256LeafPairs(dst, slots []Digest) {
	digest.SHA256Pairs((*[Capacity / 2]Digest)(dst), (*[Capacity]Digest)(slots))
}
