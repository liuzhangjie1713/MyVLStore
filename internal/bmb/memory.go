package bmb

import (
	"errors"
	"unsafe"
)

// MemoryLayout accounts for a component's arena, writer and two current views
// during publication. Batch values, retained historical views, allocator rounding
// and runtime overhead are separate from this index memory budget.
type MemoryLayout struct {
	MaxRecords  uint64
	ArenaSize   uint64
	ReserveSize uint64
}

func (m MemoryLayout) Size() uint64 { return m.ArenaSize + m.ReserveSize }

// MemoryLayoutForRecords describes the existing page layout without allocating it.
func MemoryLayoutForRecords(records uint64) (MemoryLayout, error) {
	if records == 0 || records > MaxRecords || records%Capacity != 0 {
		return MemoryLayout{}, errors.New("capacity must be a multiple of 32, at most 2^20")
	}
	q := records / Capacity
	levels := rootLevel(q) + 1
	m := MemoryLayout{MaxRecords: records}
	for l := 0; l < levels; l++ {
		m.ArenaSize += pageCount(q, leafWidth(l)) * PageBytes
	}
	// Each view can own a Buffer page and one private page per internal level.
	// Account for both sides of a publication, plus their containing objects.
	m.ReserveSize = 2*uint64(levels)*PageBytes + uint64(unsafe.Sizeof(Tree{})) + 2*uint64(unsafe.Sizeof(View{}))
	return m, nil
}

// MemoryLayoutForSize selects the largest supported multiple of 32 that fits.
// Budgets above the format limit leave the excess unused; MaxRecords reports it.
func MemoryLayoutForSize(size uint64) (MemoryLayout, error) {
	var best MemoryLayout
	for lo, hi := uint64(1), uint64(MaxRecords/Capacity); lo <= hi; {
		mid := lo + (hi-lo)/2
		m, _ := MemoryLayoutForRecords(mid * Capacity)
		if m.Size() <= size {
			best = m
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best.MaxRecords == 0 {
		return MemoryLayout{}, errors.New("write buffer size is too small for one 32-record component")
	}
	return best, nil
}
