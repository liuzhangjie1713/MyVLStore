package bmb

import (
	"bytes"
	"testing"
)

func TestPreparedBatchMatchesOrdinaryAppend(t *testing.T) {
	rows := make([]Record, 97)
	for i := range rows {
		rows[i] = Record{Key: KeyFromUint64(uint64(i + 1)), Value: bytes.Repeat([]byte{byte(i)}, 4096+i)}
	}
	cfg := DefaultConfig()
	cfg.MaxRecords = 128
	want, err := New(1, 0, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := want.AppendBatch(rows); err != nil {
		t.Fatal(err)
	}
	prepared := NewPreparedBatch(rows, SHA256)
	rows[0].Value[0] ^= 1
	prepared.Hash(4)
	values := new(MemoryValues)
	refs, err := values.AppendBatch(prepared.Records())
	if err != nil {
		t.Fatal(err)
	}
	got, err := New(1, 0, cfg, values)
	if err != nil {
		t.Fatal(err)
	}
	old := got.State()
	bad := append([]RecordRef(nil), refs...)
	bad[len(bad)-1].Size++
	if err := got.RestorePrepared(prepared, bad); err == nil || got.State() != old {
		t.Fatal("invalid prepared references advanced the tree")
	}
	if err := got.RestorePrepared(prepared, refs); err != nil {
		t.Fatal(err)
	}
	if got.State() != want.State() {
		t.Fatal("prepared append changed the authenticated state")
	}
	if err := got.RestorePrepared(NewPreparedBatch(rows[:1], SHA256), refs[:1]); err == nil {
		t.Fatal("accepted incomplete hash work")
	}
}
