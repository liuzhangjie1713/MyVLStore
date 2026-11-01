// Package digest provides the shared hash primitive; domain encodings belong
// to the protocol that invokes it.
package digest

import (
	"crypto/sha256"

	"VLStore/model"
	"github.com/zeebo/blake3"
)

func Valid(a model.Algorithm) bool { return a == model.SHA256 || a == model.BLAKE3 }

// Sum requires an algorithm already checked at the protocol boundary.
func Sum(a model.Algorithm, data []byte) model.Digest {
	if a == model.BLAKE3 {
		return model.Digest(blake3.Sum256(data))
	}
	return model.Digest(sha256.Sum256(data))
}
