//go:build linux

package disktable

import (
	"bytes"
	"path/filepath"
	"testing"

	"VLStore/model"
)

func TestFragmentVectorWriteAtLargeOffset(t *testing.T) {
	const offset = 1<<32 + 4099
	path := filepath.Join(t.TempDir(), "large.vlog")
	f, err := CreateBatchValueFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.file.Truncate(offset); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	f, err = OpenExistingValueFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	row := model.Record{Key: model.KeyFromUint64(1), Value: bytes.Repeat([]byte{0x25}, ReadChunkBytes)}
	scratch := new(FragmentScratch)
	refs, err := f.AppendFragmentWithScratch(0, 1, 0, []model.Record{row}, scratch)
	if err != nil {
		t.Fatal(err)
	}
	if cap(scratch.buf) != 0 || refs[0].Offset != offset+FragmentHeaderBytes {
		t.Fatal("fragment did not use the expected vectored offset", refs)
	}
	got, err := f.ReadFragment(t.Context(), offset)
	if err != nil {
		t.Fatal(err)
	}
	if got.End != f.Size() || got.Refs[0] != refs[0] || got.Rows[0].Key != row.Key || !bytes.Equal(got.Rows[0].Value, row.Value) {
		t.Fatal("vectored output at the sparse offset does not match the record")
	}
}
