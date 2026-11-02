package disktable

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"VLStore/model"
)

func TestFragmentScratchPreservesExactEncodingAcrossFiles(t *testing.T) {
	var scratch FragmentScratch
	for file := 0; file < 3; file++ {
		dir := t.TempDir()
		aPath, bPath := filepath.Join(dir, "plain.vlog"), filepath.Join(dir, "reused.vlog")
		a, err := CreateBatchValueFile(aPath)
		if err != nil {
			t.Fatal(err)
		}
		b, err := CreateBatchValueFile(bPath)
		if err != nil {
			t.Fatal(err)
		}
		var sequence uint64
		for batch, count := range []int{1, 100, 7, 1000, 1} {
			rows := make([]model.Record, count)
			for i := range rows {
				rows[i] = model.Record{Key: model.KeyFromUint64(sequence + uint64(i)), Value: bytes.Repeat([]byte{byte(batch + i)}, (batch+1)*193+i%17)}
			}
			want, err := a.AppendFragment(sequence, uint64(count), 0, rows)
			if err != nil {
				t.Fatal(err)
			}
			got, err := b.AppendFragmentWithScratch(sequence, uint64(count), 0, rows, &scratch)
			if err != nil {
				t.Fatal(err)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatal("scratch changed record offsets")
				}
				row, err := b.Read(got[i])
				if err != nil || row.Key != rows[i].Key || !bytes.Equal(row.Value, rows[i].Value) {
					t.Fatal("bad reused record", err)
				}
			}
			scratch.Release()
			sequence += uint64(count)
		}
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(aPath)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(bPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(want, got) {
			t.Fatal("scratch changed checksummed log bytes")
		}
	}
}
