package mmr_test

import (
	"crypto/sha256"
	"encoding/binary"
	"math/bits"
	"testing"

	"VLStore/index/mmr"
	"VLStore/model"
	"github.com/zeebo/blake3"
)

func hash(a model.Algorithm, data []byte) model.Digest {
	if a == model.BLAKE3 {
		return model.Digest(blake3.Sum256(data))
	}
	return model.Digest(sha256.Sum256(data))
}
func u64(n uint64) []byte { var b [8]byte; binary.BigEndian.PutUint64(b[:], n); return b[:] }
func leaf(a model.Algorithm, i uint64) model.Digest {
	return hash(a, append([]byte("VLStore/MMR/v1\x00"), u64(i)...))
}

// Oracle recursively constructs perfect subtrees from leaves, without production
// append, Cover, node-addressing or parent hash helpers.
func subtree(a model.Algorithm, first uint64, h int) model.Digest {
	if h == 0 {
		return leaf(a, first)
	}
	l, r := subtree(a, first, h-1), subtree(a, first+1<<uint(h-1), h-1)
	b := append([]byte("VLStore/MMR/v1\x01"), u64(first)...)
	b = append(b, byte(h))
	b = append(b, l[:]...)
	b = append(b, r[:]...)
	return hash(a, b)
}
func oracle(a model.Algorithm, n uint64) model.Digest {
	b := append([]byte("VLStore/MMR/v1\x02"), u64(n)...)
	first := uint64(0)
	for h := bits.Len64(n) - 1; h >= 0; h-- {
		if n&(uint64(1)<<uint(h)) != 0 {
			d := subtree(a, first, h)
			b = append(b, d[:]...)
			first += uint64(1) << uint(h)
		}
	}
	return hash(a, b)
}
func build(t testing.TB, a model.Algorithm, n int) (*mmr.Tree, []mmr.View) {
	t.Helper()
	tree, err := mmr.NewTree(a)
	if err != nil {
		t.Fatal(err)
	}
	views := []mmr.View{tree.View()}
	for i := 0; i < n; i++ {
		payload := u64(uint64(i))
		if mmr.Leaf(a, payload) != leaf(a, uint64(i)) {
			t.Fatal("leaf encoding")
		}
		if err := tree.Append(mmr.Leaf(a, payload)); err != nil {
			t.Fatal(err)
		}
		views = append(views, tree.View())
	}
	return tree, views
}
func TestRootsSnapshotsAndIntervals(t *testing.T) {
	for _, a := range []model.Algorithm{model.SHA256, model.BLAKE3} {
		_, views := build(t, a, 257)
		for n, v := range views {
			if v.Root() != oracle(a, uint64(n)) {
				t.Fatal("root differs", a, n)
			}
			stats := v.Stats()
			if stats.LeafHashes != uint64(n) || stats.ParentHashes != uint64(n-bits.OnesCount(uint(n))) || stats.RootHashes != uint64(n+1) {
				t.Fatal("hash counters", n, stats)
			}
		}
		for _, n := range []int{0, 1, 2, 3, 7, 8, 31, 32, 33, 127, 257} {
			v := views[n]
			step := 1
			if n > 33 {
				step = 11
			}
			for first := 0; first <= n; first += step {
				for end := first; end <= n; end += step {
					p, err := v.ProveRange(uint64(first), uint64(end))
					if err != nil {
						t.Fatal(err)
					}
					var leaves []model.Digest
					for i := first; i < end; i++ {
						leaves = append(leaves, leaf(a, uint64(i)))
					}
					if err := mmr.VerifyRange(a, uint64(n), uint64(first), uint64(end), leaves, p, v.Root()); err != nil {
						t.Fatal(n, first, end, err)
					}
					extra := append(append([]model.Digest(nil), p...), model.Digest{})
					if mmr.VerifyRange(a, uint64(n), uint64(first), uint64(end), leaves, extra, v.Root()) == nil {
						t.Fatal("extra hash accepted")
					}
					if len(leaves) > 0 {
						leaves[0][0] ^= 1
						if mmr.VerifyRange(a, uint64(n), uint64(first), uint64(end), leaves, p, v.Root()) == nil {
							t.Fatal("wrong leaf accepted")
						}
					}
				}
			}
		}
	}
}
func TestEveryExtensionAndBridgeBinding(t *testing.T) {
	for _, a := range []model.Algorithm{model.SHA256, model.BLAKE3} {
		_, views := build(t, a, 128)
		for end := 1; end < len(views); end++ {
			v := views[end]
			for start := 0; start < end; start++ {
				peaks, err := v.BlockHashes(0, uint64(start))
				if err != nil {
					t.Fatal(err)
				}
				suffix, err := v.BlockHashes(uint64(start+1), uint64(end))
				if err != nil {
					t.Fatal(err)
				}
				bridge := leaf(a, uint64(start))
				if err := mmr.Extend(a, uint64(start), uint64(end), peaks, views[start].Root(), bridge, suffix, v.Root()); err != nil {
					t.Fatal(start, end, err)
				}
				bridge[0] ^= 1
				if mmr.Extend(a, uint64(start), uint64(end), peaks, views[start].Root(), bridge, suffix, v.Root()) == nil {
					t.Fatal("disconnected bridge accepted")
				}
			}
		}
	}
}
func TestBoundsAndCanonicalCover(t *testing.T) {
	if _, err := mmr.NewTree(0); err == nil {
		t.Fatal("unsupported hash")
	}
	for _, span := range [][2]uint64{{0, 1 << 59}, {1<<58 - 1, 1<<59 - 1}, {1<<59 - 17, 1<<59 - 1}} {
		blocks, err := mmr.Cover(span[0], span[1])
		if err != nil {
			t.Fatal(err)
		}
		pos := span[0]
		for _, b := range blocks {
			width := uint64(1) << b.Height
			if b.First != pos || pos%width != 0 || width > span[1]-pos {
				t.Fatal("invalid block")
			}
			pos += width
		}
		if pos != span[1] || len(blocks) > 2*bits.Len64(span[1]) {
			t.Fatal("cover bounds")
		}
	}
	if _, err := mmr.Cover(0, ^uint64(0)); err == nil {
		t.Fatal("overflow count")
	}
	if mmr.VerifyRange(model.SHA256, 3, 2, 1, nil, nil, model.Digest{}) == nil {
		t.Fatal("reversed interval")
	}
}
