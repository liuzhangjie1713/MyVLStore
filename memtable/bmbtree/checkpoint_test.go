package bmbtree_test

import (
	"fmt"
	"testing"

	bmb "VLStore/memtable/bmbtree"
)

func TestCheckpointMetadataAndTrustedRoots(t *testing.T) {
	mutations := []struct {
		name string
		edit func(*bmb.State)
	}{
		{"version", func(s *bmb.State) { s.Version = 1 }},
		{"algorithm", func(s *bmb.State) {
			if s.Algorithm == bmb.SHA256 {
				s.Algorithm = bmb.BLAKE3
			} else {
				s.Algorithm = bmb.SHA256
			}
		}},
		{"capacity", func(s *bmb.State) { s.MaxRecords += 32 }},
		{"component", func(s *bmb.State) { s.ComponentID++ }},
		{"start-sequence", func(s *bmb.State) { s.StartSeq++ }},
		{"count", func(s *bmb.State) { s.RecordCount++ }},
		{"min-key", func(s *bmb.State) { s.MinKey = bmb.KeyFromUint64(1) }},
		{"main-max-key", func(s *bmb.State) { s.MainMaxKey = bmb.KeyFromUint64(125) }},
		{"max-key", func(s *bmb.State) { s.MaxKey = bmb.KeyFromUint64(999) }},
		{"main-root", func(s *bmb.State) { s.MainRoot[0] ^= 1 }},
		{"buffer-root", func(s *bmb.State) { s.BufferRoot[0] ^= 1 }},
	}
	for _, algorithm := range []bmb.Algorithm{bmb.SHA256, bmb.BLAKE3} {
		t.Run(fmt.Sprint(algorithm), func(t *testing.T) {
			tree := newTree(t, algorithm, 128, nil)
			rows := records(98)
			appendRows(t, tree, rows[:70])
			v := tree.AcquireView()
			old := v.State()
			trustedOldRoot := old.Root
			lo, hi := rows[60].Key, rows[67].Key
			result, rp, err := v.ProveRange(lo, hi)
			if err != nil {
				t.Fatal(err)
			}
			row, found, gp, err := v.ProveGet(rows[20].Key)
			if err != nil || !found {
				t.Fatal("point generation", err)
			}
			appendRows(t, tree, rows[70:])
			next := tree.State()
			trustedNextRoot := next.Root
			cp, err := tree.AcquireView().ProveConsistency(old)
			if err != nil {
				t.Fatal(err)
			}
			if err := bmb.VerifyRange(trustedOldRoot, old, lo, hi, result, rp); err != nil {
				t.Fatal(err)
			}
			if err := bmb.VerifyGet(trustedOldRoot, old, rows[20].Key, row, found, gp); err != nil {
				t.Fatal(err)
			}
			if err := bmb.VerifyConsistency(trustedOldRoot, old, trustedNextRoot, next, cp); err != nil {
				t.Fatal(err)
			}
			for _, mutation := range mutations {
				t.Run(mutation.name, func(t *testing.T) {
					badOld, badNext := old, next
					mutation.edit(&badOld)
					mutation.edit(&badNext)
					if oracleStateRoot(badOld) == trustedOldRoot || oracleStateRoot(badNext) == trustedNextRoot {
						t.Fatal("field absent from root commitment")
					}
					for _, recompute := range []bool{false, true} {
						if recompute {
							// The attacker can rehash its forged metadata, but cannot
							// replace the caller's independent trust anchors.
							badOld.Root = oracleStateRoot(badOld)
							badNext.Root = oracleStateRoot(badNext)
						}
						if bmb.VerifyRange(trustedOldRoot, badOld, lo, hi, result, rp) == nil {
							t.Fatal("accepted forged range checkpoint", recompute)
						}
						if bmb.VerifyGet(trustedOldRoot, badOld, rows[20].Key, row, found, gp) == nil {
							t.Fatal("accepted forged point checkpoint", recompute)
						}
						if bmb.VerifyConsistency(trustedOldRoot, badOld, trustedNextRoot, next, cp) == nil {
							t.Fatal("accepted forged old checkpoint", recompute)
						}
						if bmb.VerifyConsistency(trustedOldRoot, old, trustedNextRoot, badNext, cp) == nil {
							t.Fatal("accepted forged next checkpoint", recompute)
						}
					}
				})
			}
			wrongRoot := trustedOldRoot
			wrongRoot[0] ^= 1
			if bmb.VerifyRange(wrongRoot, old, lo, hi, result, rp) == nil ||
				bmb.VerifyGet(wrongRoot, old, rows[20].Key, row, found, gp) == nil ||
				bmb.VerifyConsistency(wrongRoot, old, trustedNextRoot, next, cp) == nil ||
				bmb.VerifyConsistency(trustedOldRoot, old, wrongRoot, next, cp) == nil {
				t.Fatal("accepted incorrect trust anchor")
			}
			// A version-1 checkpoint must not be accepted even when its own
			// rehashed root is supplied as an anchor (no downgrade support).
			legacy := old
			legacy.Version = 1
			legacy.Root = oracleStateRoot(legacy)
			if bmb.VerifyRange(legacy.Root, legacy, lo, hi, result, rp) == nil {
				t.Fatal("accepted unsupported checkpoint version")
			}
			if _, err := tree.AcquireView().ProveConsistency(legacy); err == nil {
				t.Fatal("generated proof for unsupported checkpoint version")
			}
		})
	}
}

func TestConsistencyBoundaryKeyChecks(t *testing.T) {
	for _, algorithm := range []bmb.Algorithm{bmb.SHA256, bmb.BLAKE3} {
		t.Run(fmt.Sprint(algorithm), func(t *testing.T) {
			rows := records(32800)
			for i := range rows {
				rows[i].Key = bmb.KeyFromUint64(uint64(i + 1))
			}
			tree := newTree(t, algorithm, 32800, nil)
			appendRows(t, tree, rows[:70])
			old := tree.State()
			appendRows(t, tree, rows[70:])
			next := tree.State()
			proof, err := tree.AcquireView().ProveConsistency(old)
			if err != nil {
				t.Fatal(err)
			}
			if len(proof.Keys) != 3 {
				t.Fatalf("expected three expanded wrapper keys, got %d", len(proof.Keys))
			}
			if err := bmb.VerifyConsistency(old.Root, old, next.Root, next, proof); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name string
				i    int
				key  uint64
			}{
				{"above-maximum", 0, 99999},
				{"duplicate-key", 1, 32768},
				{"cross-old-boundary", 2, 69},
				{"wrong-parent-key-with-valid-order", 2, 95},
			} {
				t.Run(tc.name, func(t *testing.T) {
					bad := proof
					bad.Keys = append([]bmb.Key(nil), proof.Keys...)
					bad.Keys[tc.i] = bmb.KeyFromUint64(tc.key)
					if bmb.VerifyConsistency(old.Root, old, next.Root, next, bad) == nil {
						t.Fatal("accepted altered wrapper key")
					}
				})
			}
			bad := proof
			bad.Keys = append(append([]bmb.Key(nil), proof.Keys...), bmb.KeyFromUint64(999))
			if bmb.VerifyConsistency(old.Root, old, next.Root, next, bad) == nil {
				t.Fatal("accepted unused maximum")
			}
			bad = proof
			bad.Keys = bad.Keys[:len(bad.Keys)-1]
			if bmb.VerifyConsistency(old.Root, old, next.Root, next, bad) == nil {
				t.Fatal("accepted missing maximum")
			}
		})
	}
}

// Prefix consistency does not certify the ordering inside opaque suffix blocks.
// This example preserves the old prefix but deliberately has key 0 after key 2.
func TestConsistencyScopeForOpaqueSuffix(t *testing.T) {
	for _, algorithm := range []bmb.Algorithm{bmb.SHA256, bmb.BLAKE3} {
		tree := newTree(t, algorithm, 32, nil)
		rows := []bmb.Record{
			{Key: bmb.KeyFromUint64(1), Value: []byte("a")},
			{Key: bmb.KeyFromUint64(2), Value: []byte("b")},
			{Key: bmb.KeyFromUint64(0), Value: []byte("c")},
			{Key: bmb.KeyFromUint64(4), Value: []byte("d")},
		}
		appendRows(t, tree, rows[:2])
		old := tree.State()
		if tree.AppendBatch(rows[2:]) == nil {
			t.Fatal("writer accepted unordered suffix")
		}
		next := old
		next.RecordCount, next.MaxKey = 4, rows[3].Key
		next.MainRoot, next.BufferRoot, next.Root = oracle(next, rows)
		block := func(first, last int) bmb.Digest {
			var slots []bmb.Digest
			for _, row := range rows[first:last] {
				slots = append(slots, combine(algorithm, row.Key, digest(algorithm, row.Value)))
			}
			return digest(algorithm, append(slots[0][:], slots[1][:]...))
		}
		proof := bmb.ConsistencyProof{Version: 2, Prefix: []bmb.Digest{block(0, 2)}, Suffix: []bmb.Digest{block(2, 4)}}
		if err := bmb.VerifyConsistency(old.Root, old, next.Root, next, proof); err != nil {
			t.Fatal("prefix-preserving opaque suffix rejected", err)
		}
	}
}
