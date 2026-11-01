package memtable

import (
	"errors"
	"io"
	"sync"

	"VLStore/model"
)

// MemoryValues stores the same self-describing records as a ValueFile.
type MemoryValues struct {
	mu   sync.RWMutex
	data []byte
}

func (s *MemoryValues) AppendBatch(rows []model.Record) ([]model.RecordRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	refs := make([]model.RecordRef, len(rows))
	end := uint64(len(s.data))
	for i, row := range rows {
		size := uint64(model.RecordHeaderBytes) + uint64(len(row.Value))
		if uint64(len(row.Value)) > uint64(^uint32(0)) || size > uint64(^uint(0)>>1) || end > uint64(^uint(0)>>1)-size {
			return nil, errors.New("record storage limit exceeded")
		}
		refs[i] = model.RecordRef{Offset: end, Size: size}
		end += size
	}
	var header [model.RecordHeaderBytes]byte
	for _, row := range rows {
		model.EncodeRecordHeader(header[:], row)
		s.data = append(s.data, header[:]...)
		s.data = append(s.data, row.Value...)
	}
	return refs, nil
}
func (s *MemoryValues) Read(ref model.RecordRef) (model.Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !ref.ValidFor(uint64(len(s.data))) {
		return model.Record{}, io.ErrUnexpectedEOF
	}
	return model.ParseRecord(append([]byte(nil), s.data[ref.Offset:ref.Offset+ref.Size]...))
}
