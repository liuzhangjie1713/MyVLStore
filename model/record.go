package model

import (
	"encoding/binary"
	"errors"
)

const RecordHeaderBytes = 20

var ErrRecord = errors.New("invalid key-value record")

// ValidFor checks lengths before callers convert to int or allocate buffers.
func (r RecordRef) ValidFor(fileBytes uint64) bool {
	return r.Size >= RecordHeaderBytes && r.Size-RecordHeaderBytes <= uint64(^uint32(0)) &&
		r.Offset <= fileBytes && r.Size <= fileBytes-r.Offset &&
		r.Size <= uint64(^uint(0)>>1)
}

// EncodeRecordHeader emits the same fixed header in memory and in ValueFile.
func EncodeRecordHeader(dst []byte, row Record) {
	copy(dst[:16], row.Key[:])
	binary.BigEndian.PutUint32(dst[16:20], uint32(len(row.Value)))
}

// ParseRecord aliases data; readers must supply caller-owned storage.
func ParseRecord(data []byte) (Record, error) {
	if len(data) < RecordHeaderBytes || uint64(binary.BigEndian.Uint32(data[16:20])) != uint64(len(data)-RecordHeaderBytes) {
		return Record{}, ErrRecord
	}
	var row Record
	copy(row.Key[:], data[:16])
	if len(data) > RecordHeaderBytes {
		row.Value = data[RecordHeaderBytes:len(data):len(data)]
	}
	return row, nil
}
