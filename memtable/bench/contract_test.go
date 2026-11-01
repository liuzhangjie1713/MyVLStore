package bench

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"VLStore/disktable"
	"VLStore/internal/testutil"
	"VLStore/memtable"
	"VLStore/model"
)

func mustTable(t testing.TB, impl Implementation, algorithm model.Algorithm, capacity uint64, values memtable.ValueStore) memtable.MemTable {
	t.Helper()
	cfg := memtable.DefaultConfig()
	cfg.Algorithm, cfg.MaxRecords = algorithm, capacity
	if values == nil {
		values = new(memtable.MemoryValues)
	}
	table, err := impl.New(7, 100, cfg, values)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func eachImplementation(t *testing.T, run func(*testing.T, Implementation, model.Algorithm)) {
	t.Helper()
	for _, impl := range Implementations() {
		for _, algorithm := range []model.Algorithm{model.SHA256, model.BLAKE3} {
			t.Run(fmt.Sprintf("%s/hash%d", impl.Name, algorithm), func(t *testing.T) { run(t, impl, algorithm) })
		}
	}
}

func checkRows(t testing.TB, got, want []model.Record) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("result count %d != %d", len(got), len(want))
	}
	for i, row := range got {
		if row.Key != want[i].Key || !bytes.Equal(row.Value, want[i].Value) {
			t.Fatalf("wrong data/order at %d", i)
		}
	}
}

func TestImplementationContracts(t *testing.T) {
	eachImplementation(t, func(t *testing.T, impl Implementation, algorithm model.Algorithm) {
		table := mustTable(t, impl, algorithm, 128, nil)
		rows := testutil.OrderedRecords(128, 17)
		empty := table.Snapshot()
		if empty.Count() != 0 {
			t.Fatal("new table not empty")
		}
		for _, bad := range [][]model.Record{nil, {rows[1], rows[0]}, {rows[0], rows[0]}} {
			if table.AppendBatch(bad) == nil || table.Snapshot().Count() != 0 || table.Snapshot().Checkpoint().RootDigest() != empty.Checkpoint().RootDigest() {
				t.Fatal("failed batch published state")
			}
		}
		if err := testutil.AppendInBatches(table, rows[:70], 7); err != nil {
			t.Fatal(err)
		}
		old := table.Snapshot()
		cp := old.Checkpoint()
		root := cp.RootDigest()
		if old.Count() != 70 || cp.Count() != 70 || cp.Kind() != impl.Name {
			t.Fatal("snapshot descriptor")
		}
		lo, hi, ok := cp.Bounds()
		if !ok || lo != rows[0].Key || hi != rows[69].Key {
			t.Fatal("snapshot bounds")
		}
		result, err := old.Range(rows[60].Key, rows[67].Key)
		if err != nil {
			t.Fatal(err)
		}
		checkRows(t, result, rows[60:68])
		if table.Snapshot().Checkpoint().RootDigest() != root {
			t.Fatal("query changed root")
		}
		if _, err := old.Range(hi, lo); !errors.Is(err, memtable.ErrInvalidRange) {
			t.Fatal("invalid range contract")
		}
		if err := testutil.AppendInBatches(table, rows[70:98], 13); err != nil {
			t.Fatal(err)
		}
		if old.Count() != 70 || old.Checkpoint().RootDigest() != root {
			t.Fatal("snapshot changed after append")
		}
		again, err := old.Range(rows[60].Key, rows[67].Key)
		if err != nil {
			t.Fatal(err)
		}
		checkRows(t, again, rows[60:68])
		result[0].Value[0] ^= 1
		row, found, err := old.Get(rows[60].Key)
		if err != nil || !found || !bytes.Equal(row.Value, rows[60].Value) {
			t.Fatal("read aliases storage")
		}
		rows[0].Value[0] ^= 1
		row, found, err = old.Get(rows[0].Key)
		if err != nil || !found || bytes.Equal(row.Value, rows[0].Value) {
			t.Fatal("writer retained input bytes")
		}
		for _, key := range []model.Key{model.KeyFromUint64(41), model.KeyFromUint64(1000)} {
			if _, found, err := old.Get(key); err != nil || found {
				t.Fatal("missing point")
			}
		}
		if err := testutil.AppendInBatches(table, rows[98:], 9); err != nil {
			t.Fatal(err)
		}
		if !table.Snapshot().Frozen() {
			t.Fatal("full table not frozen")
		}
		if !errors.Is(table.AppendBatch([]model.Record{{Key: model.KeyFromUint64(9999)}}), memtable.ErrFrozen) {
			t.Fatal("append after full")
		}
	})
}

func TestRangeProofContracts(t *testing.T) {
	eachImplementation(t, func(t *testing.T, impl Implementation, algorithm model.Algorithm) {
		table := mustTable(t, impl, algorithm, 128, nil)
		rows := testutil.OrderedRecords(98, 17)
		if err := testutil.AppendInBatches(table, rows[:70], 7); err != nil {
			t.Fatal(err)
		}
		view := table.Snapshot()
		cp := view.Checkpoint()
		root := cp.RootDigest()
		lo, hi := rows[60].Key, rows[67].Key
		result, proof, err := view.ProveRange(lo, hi)
		if errors.Is(err, memtable.ErrUnsupported) {
			t.Skip("range proofs unsupported")
		}
		if err != nil {
			t.Fatal(err)
		}
		checkRows(t, result, rows[60:68])
		if err := impl.Verifier.VerifyRange(root, cp, lo, hi, result, proof); err != nil {
			t.Fatal(err)
		}
		if table.Snapshot().Checkpoint().RootDigest() != root {
			t.Fatal("proof generation changed root")
		}
		if impl.Verifier.VerifyRange(root, cp, lo, hi, result[1:], proof) == nil {
			t.Fatal("accepted omission")
		}
		wrongRoot := root
		wrongRoot[0] ^= 1
		if impl.Verifier.VerifyRange(wrongRoot, cp, lo, hi, result, proof) == nil {
			t.Fatal("accepted wrong root")
		}
		if _, _, err := view.ProveRange(hi, lo); !errors.Is(err, memtable.ErrInvalidRange) {
			t.Fatal("invalid proof range")
		}
		if err := testutil.AppendInBatches(table, rows[70:], 13); err != nil {
			t.Fatal(err)
		}
		if err := impl.Verifier.VerifyRange(root, cp, lo, hi, result, proof); err != nil {
			t.Fatal("proof changed after later writes", err)
		}
		result[0].Value[0] ^= 1
		if impl.Verifier.VerifyRange(root, cp, lo, hi, result, proof) == nil {
			t.Fatal("accepted altered body")
		}
	})
}

func TestPointProofContracts(t *testing.T) {
	eachImplementation(t, func(t *testing.T, impl Implementation, algorithm model.Algorithm) {
		table := mustTable(t, impl, algorithm, 128, nil)
		rows := testutil.OrderedRecords(70, 17)
		if err := table.AppendBatch(rows); err != nil {
			t.Fatal(err)
		}
		view := table.Snapshot()
		cp := view.Checkpoint()
		for _, key := range []model.Key{rows[20].Key, model.KeyFromUint64(41), model.KeyFromUint64(1000)} {
			row, found, proof, err := view.ProveGet(key)
			if errors.Is(err, memtable.ErrUnsupported) {
				t.Skip("point proofs unsupported")
			}
			if err != nil {
				t.Fatal(err)
			}
			if found != (key == rows[20].Key) {
				t.Fatal("point membership")
			}
			if found {
				checkRows(t, []model.Record{row}, rows[20:21])
			}
			if err := impl.Verifier.VerifyGet(cp.RootDigest(), cp, key, row, found, proof); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestConsistencyProofContracts(t *testing.T) {
	eachImplementation(t, func(t *testing.T, impl Implementation, algorithm model.Algorithm) {
		table := mustTable(t, impl, algorithm, 128, nil)
		rows := testutil.OrderedRecords(98, 17)
		if err := table.AppendBatch(rows[:70]); err != nil {
			t.Fatal(err)
		}
		old := table.Snapshot().Checkpoint()
		if err := table.AppendBatch(rows[70:]); err != nil {
			t.Fatal(err)
		}
		view := table.Snapshot()
		next := view.Checkpoint()
		proof, err := view.ProveConsistency(old)
		if errors.Is(err, memtable.ErrUnsupported) {
			t.Skip("consistency proofs unsupported")
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := impl.Verifier.VerifyConsistency(old.RootDigest(), old, next.RootDigest(), next, proof); err != nil {
			t.Fatal(err)
		}
		wrong := old.RootDigest()
		wrong[0] ^= 1
		if impl.Verifier.VerifyConsistency(wrong, old, next.RootDigest(), next, proof) == nil {
			t.Fatal("accepted wrong old anchor")
		}
	})
}

func TestImplementationWithValueFile(t *testing.T) {
	for _, impl := range Implementations() {
		t.Run(impl.Name, func(t *testing.T) {
			file, err := disktable.OpenValueFile(t.TempDir() + "/values.dat")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			table := mustTable(t, impl, model.SHA256, 96, file)
			rows := testutil.OrderedRecords(96, 23)
			if err := testutil.AppendInBatches(table, rows, 11); err != nil {
				t.Fatal(err)
			}
			view := table.Snapshot()
			cp := view.Checkpoint()
			got, err := view.Range(rows[30].Key, rows[65].Key)
			if err != nil {
				t.Fatal(err)
			}
			checkRows(t, got, rows[30:66])
			result, proof, err := view.ProveRange(rows[30].Key, rows[65].Key)
			if !errors.Is(err, memtable.ErrUnsupported) {
				if err != nil {
					t.Fatal(err)
				}
				if err := impl.Verifier.VerifyRange(cp.RootDigest(), cp, rows[30].Key, rows[65].Key, result, proof); err != nil {
					t.Fatal(err)
				}
			}
			if exporter, ok := view.(memtable.IndexExporter); ok {
				var buf bytes.Buffer
				if n, err := exporter.WriteIndexTo(&buf); err != nil || n == 0 {
					t.Fatal("native export", err)
				}
			}
		})
	}
}
