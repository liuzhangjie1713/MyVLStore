//go:build amd64 && !purego

package digest

import (
	"encoding/binary"

	"VLStore/model"
	"github.com/klauspost/cpuid/v2"
)

// Use AVX-512 only on CPUs without SHA instructions. Go's SHA-NI path is
// already accelerated there, and this implementation is tuned for AVX-512F.
var sha256x16Available = cpuid.CPU.Supports(cpuid.AVX512F) && !cpuid.CPU.Supports(cpuid.SHA)

type state16 [8][SHA256Lanes]uint32
type block16 [16][SHA256Lanes]uint32

var initial16 = func() (s state16) {
	for i, word := range [...]uint32{
		0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
		0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
	} {
		for j := range s[i] {
			s[i][j] = word
		}
	}
	return
}()

var pairPadding16 = func() (b block16) {
	for lane := range b[0] {
		b[0][lane], b[15][lane] = 0x80000000, 64*8
	}
	return
}()

//go:noescape
func compressSHA256x16(state *state16, block *block16)

func writeDigests16(out *[SHA256Lanes]model.Digest, s *state16) {
	for lane := range out {
		for word := range s {
			binary.BigEndian.PutUint32(out[lane][word*4:], s[word][lane])
		}
	}
}

func hashSlots16(out *[SHA256Lanes]model.Digest, in *[SHA256Lanes]model.RecordHeader) {
	var block block16
	for lane, entry := range in {
		for word := 0; word < 4; word++ {
			block[word][lane] = binary.BigEndian.Uint32(entry.Key[4*word:])
		}
		for word := 0; word < 8; word++ {
			block[word+4][lane] = binary.BigEndian.Uint32(entry.ValueHash[4*word:])
		}
		block[12][lane], block[15][lane] = 0x80000000, 48*8
	}
	s := initial16
	compressSHA256x16(&s, &block)
	writeDigests16(out, &s)
}

func hashPairs16(out *[SHA256Lanes]model.Digest, in *[2 * SHA256Lanes]model.Digest) {
	var block block16
	for lane := range out {
		for word := 0; word < 8; word++ {
			block[word][lane] = binary.BigEndian.Uint32(in[2*lane][4*word:])
			block[word+8][lane] = binary.BigEndian.Uint32(in[2*lane+1][4*word:])
		}
	}
	s := initial16
	compressSHA256x16(&s, &block)
	compressSHA256x16(&s, &pairPadding16)
	writeDigests16(out, &s)
}
