package bmb

import (
	"bytes"
	"testing"
)

func TestPreparedAuthenticationPreservesPrefixesAndDiskBytes(t *testing.T) {
	const n = 32768
	rows := make([]Record, n)
	for i := range rows {
		rows[i] = Record{Key: KeyFromUint64(uint64(i + 1)), Value: bytes.Repeat([]byte{byte(i)}, []int{0, 33, 128}[i%3])}
	}
	cfg := DefaultConfig()
	cfg.MaxRecords = n
	reference, err := New(1, 0, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	values := new(MemoryValues)
	optimized, err := New(1, 0, cfg, values)
	if err != nil {
		t.Fatal(err)
	}
	var prepared PreparedBatch
	var old *View
	first := 0
	for step := 0; first < n; step++ {
		size := []int{1, 16, 14, 1, 1, 31, 32, 100, 1056, 8192}[step%10]
		end := min(n, first+size)
		batch := rows[first:end]
		if err := reference.AppendBatch(batch); err != nil {
			t.Fatal(err)
		}
		prepared.ResetBorrowed(batch, SHA256)
		prepared.EnableAuthentication(4)
		prepared.EnableLeafPrehash(uint64(first))
		prepared.Hash(4)
		refs, err := values.AppendBatch(batch)
		if err != nil {
			t.Fatal(err)
		}
		if err := optimized.RestorePrepared(&prepared, refs); err != nil {
			t.Fatal(err)
		}
		prepared.Release()
		if reference.State() != optimized.State() {
			t.Fatalf("root changed after prefix %d", end)
		}
		a, b := reference.AcquireView().Stats(), optimized.AcquireView().Stats()
		if a.SlotHashes != b.SlotHashes || a.MicroHashes != b.MicroHashes || a.MainMicroHashes != b.MainMicroHashes {
			t.Fatalf("hash accounting changed after prefix %d: %+v / %+v", end, a, b)
		}
		if end == 17 {
			old = optimized.AcquireView()
		}
		first = end
	}
	if old == nil {
		t.Fatal("missing partial old snapshot")
	}
	got, proof, err := old.ProveRange(rows[0].Key, rows[16].Key)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyRange(old.State().Root, old.State(), rows[0].Key, rows[16].Key, got, proof); err != nil {
		t.Fatal("parallel pages invalidated old snapshot", err)
	}
	var want, actual bytes.Buffer
	if _, err := reference.AcquireView().WriteIndexTo(&want); err != nil {
		t.Fatal(err)
	}
	if _, err := optimized.AcquireView().WriteIndexTo(&actual); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want.Bytes(), actual.Bytes()) {
		t.Fatal("parallel authentication changed frozen page bytes")
	}
}
