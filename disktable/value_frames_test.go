package disktable_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"testing"

	"VLStore/disktable"
	"VLStore/model"
)

func TestBatchFragmentEncodingAndMergedReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "batch.vlog")
	f, err := disktable.CreateBatchValueFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows := []model.Record{{Key: model.KeyFromUint64(1), Value: []byte("abc")}, {Key: model.KeyFromUint64(2)}}
	first, err := f.AppendFragment(10, 2, 0, rows[:1])
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.AppendFragment(10, 2, 1, rows[1:])
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	header := data[8:72]
	table := crc32.MakeTable(crc32.Castagnoli)
	if string(data[:8]) != "VLSVLG02" || string(header[:4]) != "VLB2" ||
		binary.BigEndian.Uint64(header[8:16]) != 10 || binary.BigEndian.Uint64(header[16:24]) != 2 ||
		binary.BigEndian.Uint64(header[24:32]) != 0 || binary.BigEndian.Uint64(header[32:40]) != 1 ||
		binary.BigEndian.Uint64(header[40:48]) != 23 ||
		binary.BigEndian.Uint32(header[4:8]) != crc32.Checksum(header[8:], table) ||
		binary.BigEndian.Uint32(header[48:52]) != crc32.Checksum(data[72:95], table) {
		t.Fatal("invalid independently decoded frame")
	}
	refs := append(first, second...)
	if refs[0] != (model.RecordRef{Offset: 72, Size: 23}) || refs[1] != (model.RecordRef{Offset: 159, Size: 20}) {
		t.Fatal(refs)
	}
	before := f.IOStats()
	got, err := f.ReadBatch(refs)
	if err != nil || len(got) != 2 || !bytes.Equal(got[0].Value, rows[0].Value) || got[1].Key != rows[1].Key {
		t.Fatal(got, err)
	}
	if f.IOStats().ReadCalls-before.ReadCalls != 1 {
		t.Fatal("fragment metadata broke sequential read coalescing")
	}
	for i, offset := range []uint64{8, 95} {
		part, err := f.ReadFragment(context.Background(), offset)
		if err != nil || part.Start != 10 || part.Count != 2 || part.First != uint64(i) || len(part.Rows) != 1 || part.Refs[0] != refs[i] {
			t.Fatal(part, err)
		}
	}
}

func TestBatchFragmentTornSuffixAndCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "batch.vlog")
	f, err := disktable.CreateBatchValueFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.AppendFragment(0, 1, 0, []model.Record{{Key: model.KeyFromUint64(1), Value: []byte("payload")}}); err != nil {
		t.Fatal(err)
	}
	f.Close()
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, length := range []int{8, 9, 71, 72, len(original) - 1, len(original)} {
		if err := os.WriteFile(path, original[:length], 0600); err != nil {
			t.Fatal(err)
		}
		f, err := disktable.OpenExistingValueFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := f.ReadFragment(context.Background(), 8)
		f.Close()
		if length == 8 && !errors.Is(readErr, io.EOF) || length > 8 && length < len(original) && !errors.Is(readErr, io.ErrUnexpectedEOF) || length == len(original) && readErr != nil {
			t.Fatalf("length=%d: %v", length, readErr)
		}
	}
	for _, offset := range []int{8, 8 + 8, 8 + 48, 8 + 64 + 20} {
		data := bytes.Clone(original)
		data[offset] ^= 1
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		f, err := disktable.OpenExistingValueFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := f.ReadFragment(context.Background(), 8)
		f.Close()
		if !errors.Is(readErr, disktable.ErrCorruptLog) {
			t.Fatalf("offset=%d: %v", offset, readErr)
		}
	}
}
