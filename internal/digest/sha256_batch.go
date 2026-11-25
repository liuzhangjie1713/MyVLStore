package digest

import (
	"crypto/sha256"

	"VLStore/model"
)

const SHA256Lanes = 16

// BatchSHA256Available reports whether the vector compressor is selected.
func BatchSHA256Available() bool { return sha256x16Available }

// SHA256Slots hashes Key || ValueHash for each independent header.
func SHA256Slots(out *[SHA256Lanes]model.Digest, in *[SHA256Lanes]model.RecordHeader) {
	if sha256x16Available {
		hashSlots16(out, in)
		return
	}
	var data [48]byte
	for i, entry := range in {
		copy(data[:16], entry.Key[:])
		copy(data[16:], entry.ValueHash[:])
		out[i] = sha256.Sum256(data[:])
	}
}

// SHA256Pairs hashes consecutive digest pairs. Out may alias the prefix of in.
func SHA256Pairs(out *[SHA256Lanes]model.Digest, in *[SHA256Lanes * 2]model.Digest) {
	if sha256x16Available {
		hashPairs16(out, in)
		return
	}
	var data [64]byte
	for i := range out {
		copy(data[:32], in[2*i][:])
		copy(data[32:], in[2*i+1][:])
		out[i] = sha256.Sum256(data[:])
	}
}
