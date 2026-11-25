//go:build !amd64 || purego

package digest

import "VLStore/model"

const sha256x16Available = false

func hashSlots16(*[SHA256Lanes]model.Digest, *[SHA256Lanes]model.RecordHeader) {
	panic("SHA-256 SIMD unavailable")
}

func hashPairs16(*[SHA256Lanes]model.Digest, *[2 * SHA256Lanes]model.Digest) {
	panic("SHA-256 SIMD unavailable")
}
