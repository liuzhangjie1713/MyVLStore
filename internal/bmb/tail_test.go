package bmb

import (
	"slices"
	"testing"
)

func tailTestRows(n int) []Record {
	rows := make([]Record, n)
	for i := range rows {
		rows[i] = Record{Key: KeyFromUint64(uint64(i + 1)), Value: []byte{byte(i), byte(i >> 8)}}
	}
	return rows
}

func referenceTailRoot(h hashing, slots []Digest) Digest {
	if len(slots) == 0 {
		return h.empty()[5]
	}
	if len(slots) == 1 {
		return slots[0]
	}
	split := 1
	for split*2 < len(slots) {
		split *= 2
	}
	return h.pair(referenceTailRoot(h, slots[:split]), referenceTailRoot(h, slots[split:]))
}

func TestLeafUpdateAllPrefixes(t *testing.T) {
	for _, algorithm := range []Algorithm{SHA256, BLAKE3} {
		h := hashing{algorithm}
		rows := tailTestRows(Capacity)
		var entries [Capacity]Entry
		var slots [Capacity]Digest
		for i, row := range rows {
			entries[i] = Entry{Key: row.Key, ValueHash: h.sum(row.Value)}
			slots[i] = h.slot(row.Key, entries[i].ValueHash)
		}
		legacy, compact := *newPage(0, 0, h), *newPage(0, 0, h)
		baselineCount, compactCount := uint64(0), uint64(0)
		for old := 0; old <= Capacity; old++ {
			var nextLegacy, nextCompact Page
			for end := old; end <= Capacity; end++ {
				expected, interval, prefix := legacy, legacy, compact
				var a, b, c Stats
				var dirty uint32
				for i := old; i < end; i++ {
					expected.putLeafHashed(i, entries[i], slots[i], &a)
					interval.putLeafHashed(i, entries[i], slots[i], &b)
					prefix.putLeafHashed(i, entries[i], slots[i], &c)
					dirty |= uint32(1) << uint(i)
				}
				got := h.empty()[5]
				if end > old {
					expected.rehash(dirty, h, &a)
					interval.rehashLeaf(old, false, h, &b)
					got = prefix.rehashLeaf(old, true, h, &c)
				} else if end > 0 {
					got = prefix.compactHash(0, end, h)
				}
				if interval != expected || a.MicroHashes != b.MicroHashes {
					t.Fatalf("algorithm %d, %d→%d: continuous update changed v2", algorithm, old, end)
				}
				if want := referenceTailRoot(h, slots[:end]); got != want {
					t.Fatalf("algorithm %d, %d→%d: wrong compact root", algorithm, old, end)
				}
				if end == Capacity && prefix != expected {
					t.Fatalf("algorithm %d, %d→%d: compact update changed the full leaf", algorithm, old, end)
				}
				if end == old+1 {
					nextLegacy, nextCompact = interval, prefix
					baselineCount += a.MicroHashes
					compactCount += c.MicroHashes
					if end == Capacity && c.MicroHashes != 5 {
						t.Fatalf("algorithm %d: promotion used %d merges", algorithm, c.MicroHashes)
					}
				}
			}
			legacy, compact = nextLegacy, nextCompact
		}
		if baselineCount != 160 || compactCount != 80 {
			t.Fatalf("algorithm %d: got %d baseline and %d compact merges", algorithm, baselineCount, compactCount)
		}
	}
}

func TestCompactTailCrossesPageInBothWritePaths(t *testing.T) {
	rows := tailTestRows(383)
	for _, algorithm := range []Algorithm{SHA256, BLAKE3} {
		cfg := Config{Algorithm: algorithm, MaxRecords: 384, ValueHashWorkers: 4}
		legacy, err := New(1, 0, cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		serial, err := NewWithVersion(1, 0, cfg, nil, CompactTailVersion)
		if err != nil {
			t.Fatal(err)
		}
		values := new(MemoryValues)
		parallel, err := NewWithVersion(1, 0, cfg, values, CompactTailVersion)
		if err != nil {
			t.Fatal(err)
		}
		var prepared PreparedBatch
		first := 0
		for _, end := range []int{16, 31, 34, 56, 65, 383} {
			batch := rows[first:end]
			old := parallel.AcquireView()
			var oldPage Page
			if old.buffer != nil {
				oldPage = *old.buffer
			}
			if err := legacy.AppendBatch(batch); err != nil {
				t.Fatal(err)
			}
			if err := serial.AppendBatch(batch); err != nil {
				t.Fatal(err)
			}
			prepared.ResetBorrowed(batch, algorithm)
			prepared.EnableAuthentication(4)
			prepared.EnableLeafPrehash(uint64(first))
			prepared.Hash(4)
			refs, err := values.AppendBatch(batch)
			if err != nil {
				t.Fatal(err)
			}
			if err := parallel.RestorePrepared(&prepared, refs); err != nil {
				t.Fatal(err)
			}
			prepared.Release()
			a, b := serial.AcquireView(), parallel.AcquireView()
			if a.state != b.state || a.state.MainRoot != legacy.State().MainRoot {
				t.Fatalf("algorithm %d, prefix %d: write paths disagree", algorithm, end)
			}
			for i := 0; i < end/Capacity; i++ {
				if *a.page(0, uint32(i)) != *legacy.AcquireView().page(0, uint32(i)) ||
					*a.page(0, uint32(i)) != *b.page(0, uint32(i)) {
					t.Fatalf("algorithm %d, prefix %d: full leaf %d differs", algorithm, end, i)
				}
			}
			if old.buffer != nil && *old.buffer != oldPage {
				t.Fatalf("algorithm %d, prefix %d: old view changed", algorithm, end)
			}
			if end == 34 {
				for _, view := range []*View{a, b} {
					if st := view.Stats(); st.MicroHashes-st.MainMicroHashes != 6 {
						t.Fatalf("algorithm %d: 31→34 has wrong leaf work: %+v", algorithm, st)
					}
				}
			}
			first = end
		}
		bulk, err := NewWithVersion(1, 0, cfg, nil, CompactTailVersion)
		if err != nil {
			t.Fatal(err)
		}
		if err := bulk.AppendBatch(rows); err != nil || bulk.State() != parallel.State() {
			t.Fatal("batch boundaries changed the compact state", err)
		}
	}
}

func TestCompactTailProofsAcrossLeafAndMainBoundaries(t *testing.T) {
	rows := tailTestRows(1057)
	for _, algorithm := range []Algorithm{SHA256, BLAKE3} {
		cfg := Config{Algorithm: algorithm, MaxRecords: 1088, ValueHashWorkers: 1}
		tree, err := NewWithVersion(1, 0, cfg, nil, CompactTailVersion)
		if err != nil {
			t.Fatal(err)
		}
		states := []State{tree.State()}
		var beforePromotion State
		ends := make([]int, 0, 38)
		for n := 1; n <= 34; n++ {
			ends = append(ends, n)
		}
		ends = append(ends, 63, 97, 1023, 1057)
		for _, end := range ends {
			if err := tree.AppendBatch(rows[int(tree.State().RecordCount):end]); err != nil {
				t.Fatal(err)
			}
			view, next := tree.AcquireView(), tree.State()
			if end == 63 {
				beforePromotion = next
			}
			states = append(states, next)
			for _, old := range states {
				proof, err := view.ProveConsistency(old)
				if err != nil || VerifyConsistency(old.Root, old, next.Root, next, proof) != nil {
					t.Fatalf("algorithm %d, %d→%d: consistency failed: %v", algorithm, old.RecordCount, end, err)
				}
				if old.RecordCount == 2 && end == 3 || old.RecordCount == 8 && end == 32 {
					want := 1
					if end == 32 {
						want = 2
					}
					if len(proof.Prefix) != 0 || len(proof.Suffix) != want {
						t.Fatalf("%d→%d: unexpected proof material: %+v", old.RecordCount, end, proof)
					}
					bad := proof
					bad.Suffix = slices.Clone(proof.Suffix)
					bad.Suffix[0][0] ^= 1
					if VerifyConsistency(old.Root, old, next.Root, next, bad) == nil {
						t.Fatal("accepted a changed subtree")
					}
					bad.Suffix = proof.Suffix[:want-1]
					if VerifyConsistency(old.Root, old, next.Root, next, bad) == nil {
						t.Fatal("accepted truncated consistency material")
					}
					bad = proof
					bad.Prefix = []Digest{old.BufferRoot}
					if VerifyConsistency(old.Root, old, next.Root, next, bad) == nil {
						t.Fatal("accepted redundant old root")
					}
				}
			}
			for _, span := range [][2]uint64{{1, 1}, {1, uint64(end)}, {uint64(end), uint64(end)}, {uint64(end + 1), uint64(end + 1)}} {
				lo, hi := KeyFromUint64(span[0]), KeyFromUint64(span[1])
				result, proof, err := view.ProveRange(lo, hi)
				if err != nil || VerifyRange(next.Root, next, lo, hi, result, proof) != nil {
					t.Fatalf("algorithm %d, prefix %d, range %v: %v", algorithm, end, span, err)
				}
				bad := proof
				bad.Version = 1
				if VerifyRange(next.Root, next, lo, hi, result, bad) == nil {
					t.Fatal("accepted the padded range proof version")
				}
				bad = proof
				bad.Hashes = append(slices.Clone(proof.Hashes), Digest{})
				if VerifyRange(next.Root, next, lo, hi, result, bad) == nil {
					t.Fatal("accepted unused range material")
				}
			}
		}
		rewritten, err := NewWithVersion(1, 0, cfg, nil, CompactTailVersion)
		if err != nil {
			t.Fatal(err)
		}
		changed := slices.Clone(rows[:97])
		changed[32].Value = []byte("rewritten in the promoted leaf")
		if err := rewritten.AppendBatch(changed); err != nil {
			t.Fatal(err)
		}
		proof, err := rewritten.AcquireView().ProveConsistency(beforePromotion)
		if err != nil {
			t.Fatal(err)
		}
		next := rewritten.State()
		if VerifyConsistency(beforePromotion.Root, beforePromotion, next.Root, next, proof) == nil {
			t.Fatal("accepted a changed prefix in the promoted leaf")
		}
	}
}
