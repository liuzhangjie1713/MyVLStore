package engine

import (
	"crypto/sha256"
	"encoding/binary"
	"math/bits"
	"testing"

	"VLStore/memtable/bmbtree"
	"VLStore/model"
	"github.com/zeebo/blake3"
)

func oracleHash(a model.Algorithm, data []byte) model.Digest {
	if a == model.BLAKE3 {
		return model.Digest(blake3.Sum256(data))
	}
	return model.Digest(sha256.Sum256(data))
}
func append64(data []byte, n uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], n)
	return append(data, b[:]...)
}

// The component oracle is separately covered by BMB's tests. This oracle builds
// each component independently, then recursively constructs the outer forest and
// global 146B encoding without production Descriptor/MMR/State hash helpers.
func engineOracle(t testing.TB, a model.Algorithm, k uint64, rows []model.Record) model.Digest {
	t.Helper()
	cfg := bmbtree.DefaultConfig()
	cfg.Algorithm, cfg.MaxRecords = a, k
	c := uint64(len(rows)) / k
	var frozen []bmbtree.State
	for i := uint64(0); i < c; i++ {
		tree, err := bmbtree.New(i+1, i*k, cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := tree.AppendBatch(rows[i*k : (i+1)*k]); err != nil {
			t.Fatal(err)
		}
		frozen = append(frozen, tree.State())
	}
	active, err := bmbtree.New(c+1, c*k, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if uint64(len(rows)) > c*k {
		active.AppendBatch(rows[c*k:])
	}
	var node func(uint64, int) model.Digest
	node = func(first uint64, h int) model.Digest {
		if h == 0 {
			cp := frozen[first]
			b := []byte("VLStore/MMR/v1\x00")
			for _, n := range []uint64{first, first + 1, first * k, k} {
				b = append64(b, n)
			}
			b = append(b, cp.MinKey[:]...)
			b = append(b, cp.MaxKey[:]...)
			b = append(b, cp.Root[:]...)
			return oracleHash(a, b)
		}
		l, r := node(first, h-1), node(first+(uint64(1)<<uint(h-1)), h-1)
		b := append64([]byte("VLStore/MMR/v1\x01"), first)
		b = append(b, byte(h))
		b = append(b, l[:]...)
		b = append(b, r[:]...)
		return oracleHash(a, b)
	}
	raw := append64([]byte("VLStore/MMR/v1\x02"), c)
	first := uint64(0)
	for h := bits.Len64(c) - 1; h >= 0; h-- {
		if c&(uint64(1)<<uint(h)) != 0 {
			d := node(first, h)
			raw = append(raw, d[:]...)
			first += uint64(1) << uint(h)
		}
	}
	frozenRoot := oracleHash(a, raw)
	var min, max, frozenMax model.Key
	if len(rows) > 0 {
		min, max = rows[0].Key, rows[len(rows)-1].Key
	}
	if c > 0 {
		frozenMax = rows[c*k-1].Key
	}
	raw = append([]byte("VLStore/Engine/v1"), byte(a))
	raw = append64(raw, k)
	raw = append64(raw, uint64(len(rows)))
	raw = append(raw, min[:]...)
	raw = append(raw, frozenMax[:]...)
	raw = append(raw, max[:]...)
	raw = append(raw, frozenRoot[:]...)
	cp := active.State()
	raw = append(raw, cp.Root[:]...)
	if len(raw) != 146 {
		t.Fatal("oracle encoding size")
	}
	return oracleHash(a, raw)
}
func TestGlobalRootAgainstIndependentConstruction(t *testing.T) {
	for _, a := range []model.Algorithm{model.SHA256, model.BLAKE3} {
		e := indexEngine(t, a)
		rows := designRows(594)
		pos := 0
		for _, end := range []int{0, 70, 96, 97, 594} {
			if end > pos {
				e.AppendBatch(rows[pos:end])
			}
			if e.State().Root != engineOracle(t, a, 96, rows[:end]) {
				t.Fatal("global root differs", a, end)
			}
			pos = end
		}
	}
}
