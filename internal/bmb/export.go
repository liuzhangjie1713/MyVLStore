package bmb

import (
	"encoding/binary"
	"io"
	"os"
	"unsafe"
)

type LevelLayout struct {
	Level  int
	Offset uint64
	Pages  uint64
}

func (v *View) FrozenLayout() ([]LevelLayout, error) {
	if !v.Frozen() {
		return nil, ErrNotFull
	}
	q := v.state.RecordCount / Capacity
	levels := make([]LevelLayout, rootLevel(q)+1)
	var offset uint64
	for l := range levels {
		count := pageCount(q, leafWidth(l))
		levels[l] = LevelLayout{l, offset, count}
		offset += count * PageBytes
	}
	return levels, nil
}

func pageBytes(pages []Page) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(pages))), len(pages)*PageBytes)
}

func (v *View) exportBuffers() ([][]byte, error) {
	levels, err := v.FrozenLayout()
	if err != nil {
		return nil, err
	}
	footer := make([]byte, PageBytes)
	copy(footer[:8], "BMBPG003")
	footer[8] = byte(v.state.Algorithm)
	footer[9] = byte(len(levels))
	footer[10] = v.state.Version
	for _, x := range []struct {
		offset int
		value  uint64
	}{
		{16, v.state.ComponentID}, {24, v.state.StartSeq}, {32, v.state.RecordCount}, {184, v.state.MaxRecords},
	} {
		binary.BigEndian.PutUint64(footer[x.offset:x.offset+8], x.value)
	}
	copy(footer[40:56], v.state.MinKey[:])
	copy(footer[56:72], v.state.MainMaxKey[:])
	copy(footer[72:88], v.state.MaxKey[:])
	copy(footer[88:120], v.state.MainRoot[:])
	copy(footer[120:152], v.state.BufferRoot[:])
	copy(footer[152:184], v.state.Root[:])
	out := make([][]byte, 0, len(levels)+1)
	for _, l := range levels {
		binary.BigEndian.PutUint64(footer[192+l.Level*8:], l.Offset)
		binary.BigEndian.PutUint64(footer[224+l.Level*8:], l.Pages)
		out = append(out, pageBytes(v.arenas[l.Level][:l.Pages]))
	}
	return append(out, footer), nil
}

// WriteIndexTo exports existing arena bytes without rebuilding or serializing
// index pages. The destination is an io.Writer, so this path is portable.
func (v *View) WriteIndexTo(w io.Writer) (int64, error) {
	bufs, err := v.exportBuffers()
	if err != nil {
		return 0, err
	}
	return writeBuffers(w, bufs)
}
func writeBuffers(w io.Writer, bufs [][]byte) (int64, error) {
	var total int64
	for _, buf := range bufs {
		n, err := w.Write(buf)
		total += int64(n)
		if err != nil {
			return total, err
		}
		if n != len(buf) {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}

// WriteIndexFile uses writev on Linux, retrying interruptions and partial
// writes. It neither seeks nor syncs the file; persistence policy is external.
func (v *View) WriteIndexFile(f *os.File) (int64, error) {
	bufs, err := v.exportBuffers()
	if err != nil {
		return 0, err
	}
	return writeFileBuffers(f, bufs)
}
