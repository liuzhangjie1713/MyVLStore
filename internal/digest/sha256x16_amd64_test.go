//go:build amd64 && !purego

package digest

import (
	"fmt"
	"math/rand"
	"testing"

	"VLStore/model"
)

func batchInputs() (heads [SHA256Lanes]model.RecordHeader, pairs [2 * SHA256Lanes]model.Digest) {
	r := rand.New(rand.NewSource(19))
	for i := range heads {
		r.Read(heads[i].Key[:])
		r.Read(heads[i].ValueHash[:])
	}
	for i := range pairs {
		r.Read(pairs[i][:])
	}
	return
}

func TestSHA256x16MatchesScalar(t *testing.T) {
	if !sha256x16Available {
		t.Skip("AVX-512 path unavailable")
	}
	r := rand.New(rand.NewSource(19))
	for sample := 0; sample < 128; sample++ {
		var heads [SHA256Lanes]model.RecordHeader
		var pairs [2 * SHA256Lanes]model.Digest
		if sample > 0 {
			for i := range heads {
				r.Read(heads[i].Key[:])
				r.Read(heads[i].ValueHash[:])
			}
			for i := range pairs {
				r.Read(pairs[i][:])
			}
		}
		var slots, parents [SHA256Lanes]model.Digest
		SHA256Slots(&slots, &heads)
		SHA256Pairs(&parents, &pairs)
		sha256x16Available = false
		var wantSlots, wantParents [SHA256Lanes]model.Digest
		SHA256Slots(&wantSlots, &heads)
		SHA256Pairs(&wantParents, &pairs)
		sha256x16Available = true
		if slots != wantSlots || parents != wantParents {
			t.Fatalf("sample %d: slots=%t parents=%t", sample, slots == wantSlots, parents == wantParents)
		}
		SHA256Pairs((*[SHA256Lanes]model.Digest)(pairs[:SHA256Lanes]), &pairs)
		if *(*[SHA256Lanes]model.Digest)(pairs[:SHA256Lanes]) != wantParents {
			t.Fatal("in-place pairs differ")
		}
	}
}

func BenchmarkSHA256Batch16(b *testing.B) {
	heads, pairs := batchInputs()
	var out [SHA256Lanes]model.Digest
	supported := sha256x16Available
	defer func() { sha256x16Available = supported }()
	for _, test := range []struct {
		bytes int
		hash  func()
	}{
		{48, func() { SHA256Slots(&out, &heads) }},
		{64, func() { SHA256Pairs(&out, &pairs) }},
	} {
		for _, simd := range []bool{false, true} {
			if simd && !supported {
				continue
			}
			b.Run(fmt.Sprintf("%d/SIMD=%t", test.bytes, simd), func(b *testing.B) {
				sha256x16Available = simd
				b.SetBytes(int64(test.bytes * SHA256Lanes))
				b.ReportAllocs()
				for b.Loop() {
					test.hash()
				}
			})
		}
	}
}
