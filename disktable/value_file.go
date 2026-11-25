// Package disktable implements immutable BMB disk tables, paired value files
// and frozen-component publication for the research prototype.
package disktable

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"VLStore/model"
)

// ValueFile stores [Key(16) | ValueLength(4) | Value] records. V1 is the legacy
// unframed component store; V2 groups records into checksummed batch fragments.
// References address records, not frame metadata. The engine owns commits.
const ValueFileHeaderBytes = 8
const valueFileMagic = "VLSVLG01"
const batchValueFileMagic = "VLSVLG02"

type ValueFile struct {
	mu        sync.Mutex
	file      *os.File
	offset    uint64
	syncedEnd uint64 // zero until confirmed by Sync or after a truncation
	size      atomic.Uint64
	appendErr error // a failed rollback prevents subsequent appends
	framed    bool
	readCalls atomic.Uint64
	readBytes atomic.Uint64
}

func openValueFile(path string, flags int, initialize bool, framed bool) (*ValueFile, error) {
	f, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() == 0 && initialize {
		magic := valueFileMagic
		if framed {
			magic = batchValueFileMagic
		}
		if n, err := f.WriteAt([]byte(magic), 0); err != nil {
			return nil, err
		} else if n != ValueFileHeaderBytes {
			return nil, io.ErrShortWrite
		}
		info, err = f.Stat()
		if err != nil {
			return nil, err
		}
	}
	var header [ValueFileHeaderBytes]byte
	if _, err := f.ReadAt(header[:], 0); err != nil {
		return nil, err
	}
	if string(header[:]) != valueFileMagic && string(header[:]) != batchValueFileMagic {
		return nil, errors.New("unsupported value file format")
	}
	s := &ValueFile{file: f, offset: uint64(info.Size()), framed: string(header[:]) == batchValueFileMagic}
	s.size.Store(s.offset)
	ok = true
	return s, nil
}

func OpenValueFile(path string) (*ValueFile, error) {
	return openValueFile(path, os.O_CREATE|os.O_RDWR, true, false)
}
func OpenReadOnlyValueFile(path string) (*ValueFile, error) {
	return openValueFile(path, os.O_RDONLY, false, false)
}

// OpenExistingValueFile opens an existing log for appends without creating a
// missing file. The engine must validate its checkpoint and recover any suffix.
func OpenExistingValueFile(path string) (*ValueFile, error) {
	return openValueFile(path, os.O_RDWR, false, false)
}
func CreateValueFile(path string) (*ValueFile, error) {
	return openValueFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, true, false)
}

// CreateBatchValueFile creates the framed log used by atomic engine batches.
func CreateBatchValueFile(path string) (*ValueFile, error) {
	return openValueFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, true, true)
}

func (s *ValueFile) Framed() bool { return s.framed }
func (s *ValueFile) Size() uint64 { return s.size.Load() }

func (s *ValueFile) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncedEnd = 0
	return s.file.Close()
}

// AppendBatch uses bounded sequential writes. A failed write rolls back to the
// previous published end; no partial batch becomes available to the index.
func (s *ValueFile) AppendBatch(rows []model.Record) ([]model.RecordRef, error) {
	if s.framed {
		return nil, errors.New("framed value logs require AppendFragment")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.appendErr != nil {
		return nil, s.appendErr
	}
	refs := make([]model.RecordRef, len(rows))
	end := s.offset
	for i, row := range rows {
		size := uint64(model.RecordHeaderBytes) + uint64(len(row.Value))
		if uint64(len(row.Value)) > uint64(^uint32(0)) || end > uint64(1<<63-1)-size {
			return nil, errors.New("value file limit exceeded")
		}
		refs[i] = model.RecordRef{Offset: end, Size: size}
		end += size
	}
	capacity := min(uint64(ReadChunkBytes), end-s.offset)
	buf := make([]byte, 0, int(capacity))
	writtenEnd := s.offset
	flush := func() error {
		if len(buf) == 0 {
			return nil
		}
		n, err := s.file.WriteAt(buf, int64(writtenEnd))
		writtenEnd += uint64(n)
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
	rollback := func(err error) ([]model.RecordRef, error) {
		s.syncedEnd = 0
		if truncateErr := s.file.Truncate(int64(s.offset)); truncateErr != nil {
			s.appendErr = errors.Join(err, truncateErr)
			return nil, s.appendErr
		}
		return nil, err
	}
	var header [model.RecordHeaderBytes]byte
	for _, row := range rows {
		model.EncodeRecordHeader(header[:], row)
		if err := write(header[:]); err != nil {
			return rollback(err)
		}
		if err := write(row.Value); err != nil {
			return rollback(err)
		}
	}
	if err := flush(); err != nil {
		return rollback(err)
	}
	s.offset = end
	s.size.Store(end)
	return refs, nil
}

// Sync confirms writes through this handle. Callers sync directory entries separately.
func (s *ValueFile) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.appendErr != nil {
		return s.appendErr
	}
	if s.syncedEnd != 0 && s.syncedEnd == s.offset {
		return nil
	}
	if err := s.file.Sync(); err != nil {
		return err
	}
	s.syncedEnd = s.offset
	return nil
}

type ValueIOStats struct{ ReadCalls, ReadBytes uint64 }

func (s *ValueFile) IOStats() ValueIOStats {
	return ValueIOStats{s.readCalls.Load(), s.readBytes.Load()}
}
func (s *ValueFile) readAt(dst []byte, offset int64) error {
	if len(dst) == 0 {
		return nil
	}
	n, err := s.file.ReadAt(dst, offset)
	s.readCalls.Add(1)
	s.readBytes.Add(uint64(n))
	if n == len(dst) {
		return nil
	}
	if err == nil {
		return io.ErrUnexpectedEOF
	}
	return err
}
func (s *ValueFile) validRef(ref model.RecordRef) bool {
	return ref.Offset >= ValueFileHeaderBytes && ref.ValidFor(s.size.Load())
}
func (s *ValueFile) Read(ref model.RecordRef) (model.Record, error) {
	if !s.validRef(ref) {
		return model.Record{}, io.ErrUnexpectedEOF
	}
	data := make([]byte, int(ref.Size))
	for start := 0; start < len(data); {
		end := min(len(data), start+ReadChunkBytes)
		if err := s.readAt(data[start:end], int64(ref.Offset)+int64(start)); err != nil {
			return model.Record{}, err
		}
		start = end
	}
	return model.ParseRecord(data)
}

// Scan replays exactly [file header,end), not any newer bytes after a saved
// checkpoint. It is read-only and uses a bounded sequential buffer. Each row
// owns its body, so callbacks may collect bounded batches for index rebuilding.
func (s *ValueFile) Scan(ctx context.Context, end uint64, consume func(model.Record, model.RecordRef) error) error {
	if end < ValueFileHeaderBytes || end > s.size.Load() || consume == nil {
		return model.ErrRecord
	}
	if s.framed {
		for offset := uint64(ValueFileHeaderBytes); offset < end; {
			fragment, err := s.ReadFragment(ctx, offset)
			if err != nil {
				return err
			}
			if fragment.End > end {
				return io.ErrUnexpectedEOF
			}
			for i, row := range fragment.Rows {
				if err := consume(row, fragment.Refs[i]); err != nil {
					return err
				}
			}
			offset = fragment.End
		}
		return ctx.Err()
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(s.file, ValueFileHeaderBytes, int64(end-ValueFileHeaderBytes)), ReadChunkBytes)
	offset := uint64(ValueFileHeaderBytes)
	var header [model.RecordHeaderBytes]byte
	for offset < end {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := io.ReadFull(reader, header[:]); err != nil {
			return err
		}
		length := uint64(binary.BigEndian.Uint32(header[16:20]))
		ref := model.RecordRef{Offset: offset, Size: model.RecordHeaderBytes + length}
		if !ref.ValidFor(end) {
			return io.ErrUnexpectedEOF
		}
		var row model.Record
		copy(row.Key[:], header[:16])
		if length > 0 {
			row.Value = make([]byte, int(length))
			if _, err := io.ReadFull(reader, row.Value); err != nil {
				return err
			}
		}
		if err := consume(row, ref); err != nil {
			return err
		}
		offset += ref.Size
	}
	return ctx.Err()
}
