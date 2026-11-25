package disktable

import (
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"

	"VLStore/model"
)

const FragmentHeaderBytes = 64

// MaxBatchBytes bounds recovery allocations and the encoded body of one batch.
// Fragment headers are additional. It does not limit the database size.
const MaxBatchBytes = 64 << 20

var ErrCorruptLog = errors.New("corrupt batch value log")
var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// BatchFragment identifies one component-local part of a logical batch. First
// is a record offset within that batch; First==0 starts it, and First+len(Rows)
// ==Count ends it. The complete sequence, not any individual fragment, commits.
type BatchFragment struct {
	Start, Count, First uint64
	End                 uint64
	Rows                []model.Record
	Refs                []model.RecordRef
}

func (s *ValueFile) AppendFragment(start, count, first uint64, rows []model.Record) ([]model.RecordRef, error) {
	return s.appendFragment(start, count, first, rows, nil)
}

// AppendFragmentWithScratch borrows one writer-owned scratch object. The
// returned refs remain valid until its next use; no reader retains the buffers.
func (s *ValueFile) AppendFragmentWithScratch(start, count, first uint64, rows []model.Record, scratch *FragmentScratch) ([]model.RecordRef, error) {
	return s.appendFragment(start, count, first, rows, scratch)
}

func (s *ValueFile) appendFragment(start, count, first uint64, rows []model.Record, scratch *FragmentScratch) ([]model.RecordRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.framed || s.appendErr != nil {
		return nil, errors.Join(ErrCorruptLog, s.appendErr)
	}
	if len(rows) == 0 || first >= count || uint64(len(rows)) > count-first || count > MaxBatchBytes/model.RecordHeaderBytes || start > ^uint64(0)-count {
		return nil, model.ErrRecord
	}
	var headers []byte
	if scratch != nil {
		if cap(scratch.headers) < len(rows)*model.RecordHeaderBytes {
			scratch.headers = make([]byte, len(rows)*model.RecordHeaderBytes)
		}
		headers = scratch.headers[:len(rows)*model.RecordHeaderBytes]
	}
	var size uint64
	crc := crc32.New(castagnoli)
	var recordHeader [model.RecordHeaderBytes]byte
	for i, row := range rows {
		if uint64(len(row.Value)) > MaxBatchBytes || size+model.RecordHeaderBytes+uint64(len(row.Value)) > MaxBatchBytes {
			return nil, model.ErrRecord
		}
		size += model.RecordHeaderBytes + uint64(len(row.Value))
		headerBytes := recordHeader[:]
		if headers != nil {
			headerBytes = headers[i*model.RecordHeaderBytes : (i+1)*model.RecordHeaderBytes]
		}
		model.EncodeRecordHeader(headerBytes, row)
		crc.Write(headerBytes)
		crc.Write(row.Value)
	}
	if s.offset > uint64(1<<63-1)-FragmentHeaderBytes-size {
		return nil, model.ErrRecord
	}
	var header [FragmentHeaderBytes]byte
	copy(header[:4], "VLB2")
	for i, n := range []uint64{start, count, first, uint64(len(rows)), size} {
		binary.BigEndian.PutUint64(header[8+i*8:], n)
	}
	binary.BigEndian.PutUint32(header[48:52], crc.Sum32())
	binary.BigEndian.PutUint32(header[4:8], crc32.Checksum(header[8:], castagnoli))
	var refs []model.RecordRef
	if scratch == nil {
		refs = make([]model.RecordRef, len(rows))
	} else {
		if cap(scratch.refs) < len(rows) {
			scratch.refs = make([]model.RecordRef, len(rows))
		}
		refs = scratch.refs[:len(rows)]
	}
	var err error
	// Keep packing small records contiguously. For large fragments of large
	// records, gathering headers and values avoids copying the value bodies.
	if fragmentVectorWrites && scratch != nil && size >= ReadChunkBytes && size >= 1024*uint64(len(rows)) {
		err = writeFragmentVectors(s.file, int64(s.offset), header[:], headers, rows, refs)
	} else {
		var buf []byte
		capacity := min(ReadChunkBytes, int(size)+FragmentHeaderBytes)
		if scratch == nil {
			buf = make([]byte, 0, capacity)
		} else {
			if cap(scratch.buf) < capacity {
				scratch.buf = make([]byte, 0, capacity)
			}
			buf = scratch.buf[:0]
		}
		err = s.writeBufferedFragment(header[:], headers, rows, refs, buf)
	}
	if err != nil {
		s.syncedEnd = 0
		if truncateErr := s.file.Truncate(int64(s.offset)); truncateErr != nil {
			s.appendErr = errors.Join(err, truncateErr)
		}
		return nil, errors.Join(err, s.appendErr)
	}
	s.offset += FragmentHeaderBytes + size
	s.size.Store(s.offset)
	return refs, nil
}

func (s *ValueFile) writeBufferedFragment(header, headers []byte, rows []model.Record, refs []model.RecordRef, buf []byte) error {
	end := s.offset
	flush := func() error {
		n, err := s.file.WriteAt(buf, int64(end))
		end += uint64(n)
		if err == nil && n != len(buf) {
			err = io.ErrShortWrite
		}
		buf = buf[:0]
		return err
	}
	write := func(data []byte) error {
		for len(data) > 0 {
			n := min(len(data), cap(buf)-len(buf))
			buf = append(buf, data[:n]...)
			data = data[n:]
			if len(buf) == cap(buf) {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := write(header); err != nil {
		return err
	}
	var recordHeader [model.RecordHeaderBytes]byte
	offset := s.offset + FragmentHeaderBytes
	for i, row := range rows {
		headerBytes := recordHeader[:]
		if headers != nil {
			headerBytes = headers[i*model.RecordHeaderBytes : (i+1)*model.RecordHeaderBytes]
		} else {
			model.EncodeRecordHeader(headerBytes, row)
		}
		if err := write(headerBytes); err != nil {
			return err
		}
		if err := write(row.Value); err != nil {
			return err
		}
		refs[i] = model.RecordRef{Offset: offset, Size: model.RecordHeaderBytes + uint64(len(row.Value))}
		offset += refs[i].Size
	}
	if len(buf) > 0 {
		return flush()
	}
	return nil
}

// ReadFragment validates both CRCs before returning rows. Recovery reads are
// deliberately excluded from query IOStats. EOF denotes an absent fragment;
// UnexpectedEOF denotes a torn suffix. A CRC mismatch is corruption, not EOF.
func (s *ValueFile) ReadFragment(ctx context.Context, offset uint64) (BatchFragment, error) {
	var f BatchFragment
	if err := ctx.Err(); err != nil {
		return f, err
	}
	if !s.framed || offset < ValueFileHeaderBytes || offset > s.Size() {
		return f, ErrCorruptLog
	}
	var header [FragmentHeaderBytes]byte
	n, err := s.file.ReadAt(header[:], int64(offset))
	if n != len(header) {
		if err != nil && !errors.Is(err, io.EOF) {
			return f, err
		}
		if n == 0 {
			return f, io.EOF
		}
		return f, io.ErrUnexpectedEOF
	}
	if string(header[:4]) != "VLB2" || binary.BigEndian.Uint32(header[4:8]) != crc32.Checksum(header[8:], castagnoli) {
		return f, ErrCorruptLog
	}
	f.Start = binary.BigEndian.Uint64(header[8:16])
	f.Count = binary.BigEndian.Uint64(header[16:24])
	f.First = binary.BigEndian.Uint64(header[24:32])
	count := binary.BigEndian.Uint64(header[32:40])
	size := binary.BigEndian.Uint64(header[40:48])
	if f.Count == 0 || f.Count > MaxBatchBytes/model.RecordHeaderBytes || f.Start > ^uint64(0)-f.Count || f.First >= f.Count || count == 0 || count > f.Count-f.First || size > MaxBatchBytes || count > size/model.RecordHeaderBytes {
		return f, ErrCorruptLog
	}
	f.End = offset + FragmentHeaderBytes + size
	if f.End < offset || f.End > s.Size() {
		return f, io.ErrUnexpectedEOF
	}
	data := make([]byte, int(size))
	if _, err := s.file.ReadAt(data, int64(offset)+FragmentHeaderBytes); err != nil {
		return f, err
	}
	if crc32.Checksum(data, castagnoli) != binary.BigEndian.Uint32(header[48:52]) {
		return f, ErrCorruptLog
	}
	f.Rows = make([]model.Record, 0, int(count))
	f.Refs = make([]model.RecordRef, 0, int(count))
	for pos := uint64(0); uint64(len(f.Rows)) < count; {
		if size-pos < model.RecordHeaderBytes {
			return BatchFragment{}, ErrCorruptLog
		}
		length := model.RecordHeaderBytes + uint64(binary.BigEndian.Uint32(data[pos+16:pos+20]))
		if length > size-pos {
			return BatchFragment{}, ErrCorruptLog
		}
		row, err := model.ParseRecord(data[pos : pos+length : pos+length])
		if err != nil {
			return BatchFragment{}, ErrCorruptLog
		}
		f.Rows = append(f.Rows, row)
		f.Refs = append(f.Refs, model.RecordRef{Offset: offset + FragmentHeaderBytes + pos, Size: length})
		pos += length
		if uint64(len(f.Rows)) == count && pos != size {
			return BatchFragment{}, ErrCorruptLog
		}
	}
	return f, nil
}

// Truncate is used only by the exclusive recovery writer, before readers exist.
func (s *ValueFile) Truncate(end uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if end < ValueFileHeaderBytes || end > s.offset {
		return model.ErrRecord
	}
	s.syncedEnd = 0
	if err := s.file.Truncate(int64(end)); err != nil {
		return err
	}
	s.offset = end
	s.size.Store(end)
	s.appendErr = nil
	return nil
}
