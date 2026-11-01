package disktable_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"VLStore/disktable"
	"VLStore/memtable"
	"VLStore/model"
)

var _ memtable.ValueStore = (*disktable.ValueFile)(nil)

func TestValueFileReopenAndOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "values.dat")
	file, err := disktable.OpenValueFile(path)
	if err != nil {
		t.Fatal(err)
	}
	input := []model.Record{{Key: model.KeyFromUint64(1), Value: []byte("alpha")}, {Key: model.KeyFromUint64(2)}, {Key: model.KeyFromUint64(3), Value: []byte("beta")}}
	refs, err := file.AppendBatch(input)
	if err != nil {
		t.Fatal(err)
	}
	input[0].Value[0] = 'x'
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	file, err = disktable.OpenValueFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for i, expected := range []string{"alpha", "", "beta"} {
		got, err := file.Read(refs[i])
		if err != nil || got.Key != input[i].Key || !bytes.Equal(got.Value, []byte(expected)) {
			t.Fatalf("read %d: %q %v", i, got, err)
		}
		if len(got.Value) > 0 {
			got.Value[0] ^= 1
			again, err := file.Read(refs[i])
			if err != nil || !bytes.Equal(again.Value, []byte(expected)) {
				t.Fatal("caller modified stored bytes")
			}
		}
	}
	more, err := file.AppendBatch([]model.Record{{Key: model.KeyFromUint64(4), Value: []byte("tail")}})
	if err != nil || more[0].Offset != disktable.ValueFileHeaderBytes+3*model.RecordHeaderBytes+9 {
		t.Fatalf("reopen append: %v %v", more, err)
	}
}

func TestValueFileRecordLayoutAndScan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "records.vlog")
	f, err := disktable.CreateValueFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows := []model.Record{{Key: model.KeyFromUint64(1), Value: []byte("abc")}, {Key: model.KeyFromUint64(2)}}
	refs, err := f.AppendBatch(rows)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Independently decode the physical layout: no batch header or padding.
	if len(data) != 8+20+3+20 || string(data[:8]) != "VLSVLG01" || !bytes.Equal(data[8:24], rows[0].Key[:]) || binary.BigEndian.Uint32(data[24:28]) != 3 || string(data[28:31]) != "abc" || !bytes.Equal(data[31:47], rows[1].Key[:]) || binary.BigEndian.Uint32(data[47:51]) != 0 {
		t.Fatal("unexpected record layout")
	}
	if refs[0] != (model.RecordRef{Offset: 8, Size: 23}) || refs[1] != (model.RecordRef{Offset: 31, Size: 20}) {
		t.Fatal(refs)
	}
	var got []model.Record
	if err := f.Scan(context.Background(), 31, func(row model.Record, ref model.RecordRef) error {
		if ref != refs[len(got)] {
			t.Fatal("scan changed reference")
		}
		got = append(got, row)
		return nil
	}); err != nil || len(got) != 1 || !bytes.Equal(got[0].Value, rows[0].Value) {
		t.Fatal("prefix scan", err)
	}
	if err := f.Scan(context.Background(), 30, func(model.Record, model.RecordRef) error { return nil }); err == nil {
		t.Fatal("accepted partial record")
	}
	bad := refs[0]
	bad.Size--
	if _, err := f.Read(bad); err == nil {
		t.Fatal("accepted inconsistent size")
	}
	if _, err := f.ReadBatch([]model.RecordRef{bad}); err == nil {
		t.Fatal("batch accepted inconsistent size")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.Scan(ctx, f.Size(), func(model.Record, model.RecordRef) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
