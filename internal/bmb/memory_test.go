package bmb

import "testing"

func TestMemoryLayoutArenaMatchesAllocation(t *testing.T) {
	for _, records := range []uint64{32, 96, 1024, 1056, 32768} {
		layout, err := MemoryLayoutForRecords(records)
		if err != nil {
			t.Fatal(err)
		}
		cfg := DefaultConfig()
		cfg.MaxRecords = records
		tree, err := New(1, 0, cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := tree.AcquireView().Stats().PageBytesReserved; got != layout.ArenaSize {
			t.Fatalf("K=%d: allocated arena %d, planned %d", records, got, layout.ArenaSize)
		}
		if layout.ReserveSize < 2*PageBytes {
			t.Fatal("missing publication reserves", layout)
		}
	}
}

func TestMemoryBudgetSelectsLargestSupportedCapacity(t *testing.T) {
	minimum, _ := MemoryLayoutForRecords(Capacity)
	maximum, _ := MemoryLayoutForRecords(MaxRecords)
	for _, size := range []uint64{minimum.Size(), 32 << 10, 1 << 20, 64 << 20, maximum.Size(), ^uint64(0)} {
		layout, err := MemoryLayoutForSize(size)
		if err != nil {
			t.Fatal(err)
		}
		if layout.MaxRecords%Capacity != 0 || layout.Size() > size {
			t.Fatal("layout exceeds budget or is misaligned", size, layout)
		}
		if layout.MaxRecords < MaxRecords {
			next, _ := MemoryLayoutForRecords(layout.MaxRecords + Capacity)
			if next.Size() <= size {
				t.Fatal("a larger capacity would fit", size, layout, next)
			}
		}
	}
	for _, size := range []uint64{0, minimum.Size() - 1} {
		if _, err := MemoryLayoutForSize(size); err == nil {
			t.Fatal("accepted insufficient budget", size)
		}
	}
	for _, records := range []uint64{0, 33, MaxRecords + Capacity} {
		if _, err := MemoryLayoutForRecords(records); err == nil {
			t.Fatal("accepted unsupported capacity", records)
		}
	}
}
