package disktable_test

import (
	"bytes"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"VLStore/disktable"
	"VLStore/model"
)

func TestValueBatchGapsEmptyAndLarge(t *testing.T) {
	file, err := disktable.CreateValueFile(filepath.Join(t.TempDir(), "body"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	large := bytes.Repeat([]byte("x"), disktable.ReadChunkBytes+7)
	input := []model.Value{nil, []byte("ab"), []byte("gap"), []byte("cd"), nil, large}
	rows := make([]model.Record, len(input))
	for i, value := range input {
		rows[i] = model.Record{Key: model.KeyFromUint64(uint64(i)), Value: value}
	}
	refs, err := file.AppendBatch(rows)
	if err != nil {
		t.Fatal(err)
	}
	selected := []model.RecordRef{refs[0], refs[1], refs[3], refs[4], refs[5]}
	before := file.IOStats()
	got, err := file.ReadBatch(selected)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []model.Value{nil, []byte("ab"), []byte("cd"), nil, large} {
		if !bytes.Equal(got[i].Value, want) {
			t.Fatal("wrong batch body", i)
		}
	}
	if calls := file.IOStats().ReadCalls - before.ReadCalls; calls != 4 {
		t.Fatal("gap/chunk reads", calls)
	}
	got[1].Value[0] = 'z'
	again, err := file.Read(refs[1])
	if err != nil || string(again.Value) != "ab" {
		t.Fatal("storage aliased")
	}
	for _, ref := range []model.RecordRef{{Offset: ^uint64(0), Size: 2}, {Offset: 1 << 40, Size: 1}, {Offset: 1 << 40, Size: 0}} {
		if _, err := file.Read(ref); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal(err)
		}
		if _, err := file.ReadBatch([]model.RecordRef{ref}); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal(err)
		}
	}
}
