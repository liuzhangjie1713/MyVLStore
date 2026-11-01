package disktable

import (
	"io"

	"VLStore/model"
)

const ReadChunkBytes = 1 << 20

// ReadBatch merges adjacent complete records into reads of at most 1 MiB.
// Record headers are included, so even empty values preserve adjacency.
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
				if next.Offset != end || next.Size > ReadChunkBytes-(end-ref.Offset) {
					break
				}
				end += next.Size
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
		pos := 0
		for k := i; k < j; k++ {
			size := int(refs[k].Size)
			row, err := model.ParseRecord(data[pos : pos+size : pos+size])
			if err != nil {
				return nil, err
			}
			out[k] = row
			pos += size
		}
		i = j
	}
	return out, nil
}
