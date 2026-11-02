package disktable

import (
	"io"

	"VLStore/model"
)

const ReadChunkBytes = 1 << 20

// ReadBatch merges adjacent complete records into reads of at most 1 MiB.
// V2 also merges across a frame header so batching does not fragment range I/O.
func (s *ValueFile) ReadBatch(refs []model.RecordRef) ([]model.Record, error) {
	for _, ref := range refs {
		if !s.validRef(ref) {
			return nil, io.ErrUnexpectedEOF
		}
	}
	out := make([]model.Record, len(refs))
	for i := 0; i < len(refs); {
		ref := refs[i]
		end := ref.Offset + ref.Size
		j := i + 1
		if ref.Size <= ReadChunkBytes {
			for j < len(refs) {
				next := refs[j]
				gap := uint64(0)
				if s.framed {
					gap = FragmentHeaderBytes
				}
				if next.Offset < end || next.Offset-end > gap || next.Offset-ref.Offset > ReadChunkBytes || next.Size > ReadChunkBytes-(next.Offset-ref.Offset) {
					break
				}
				end = next.Offset + next.Size
				j++
			}
		}
		data := make([]byte, int(end-ref.Offset))
		for start := 0; start < len(data); {
			stop := min(len(data), start+ReadChunkBytes)
			if err := s.readAt(data[start:stop], int64(ref.Offset)+int64(start)); err != nil {
				return nil, err
			}
			start = stop
		}
		for k := i; k < j; k++ {
			pos := int(refs[k].Offset - ref.Offset)
			size := int(refs[k].Size)
			row, err := model.ParseRecord(data[pos : pos+size : pos+size])
			if err != nil {
				return nil, err
			}
			out[k] = row
		}
		i = j
	}
	return out, nil
}
