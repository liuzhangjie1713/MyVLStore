package bmbtree

import (
	"errors"
	"io"
	"os"
	"sync"
)

// ValueStore owns immutable appended bytes. Implementations must allow reads
// concurrently with appends. An unsuccessful batch may leave unreachable bytes.
type ValueStore interface {
	AppendBatch(values [][]byte) ([]ValueRef, error)
	Read(ref ValueRef) ([]byte, error)
}

type MemoryValues struct {
	mu   sync.RWMutex
	data []byte
}

func (s *MemoryValues) AppendBatch(values [][]byte) ([]ValueRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	refs := make([]ValueRef, len(values))
	for i, v := range values {
		if uint64(len(v)) > uint64(^uint32(0)) {
			return nil, errors.New("value exceeds uint32 length")
		}
		refs[i] = ValueRef{uint64(len(s.data)), uint32(len(v))}
		s.data = append(s.data, v...)
	}
	return refs, nil
}
func (s *MemoryValues) Read(ref ValueRef) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	end := ref.Offset + uint64(ref.Length)
	if end < ref.Offset || end > uint64(len(s.data)) {
		return nil, io.ErrUnexpectedEOF
	}
	return append([]byte(nil), s.data[ref.Offset:end]...), nil
}

// FileValues supplies the prototype's paired append-only Value File. It does
// not implement WAL, recovery or a durability acknowledgement protocol.
type FileValues struct {
	mu     sync.Mutex
	file   *os.File
	offset uint64
}

func OpenValueFile(path string) (*FileValues, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &FileValues{file: f, offset: uint64(info.Size())}, nil
}
func (s *FileValues) Close() error { return s.file.Close() }
func (s *FileValues) AppendBatch(values [][]byte) ([]ValueRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	refs := make([]ValueRef, len(values))
	for i, v := range values {
		if uint64(len(v)) > uint64(^uint32(0)) || s.offset > uint64(1<<63-1)-uint64(len(v)) {
			return nil, errors.New("value file limit exceeded")
		}
		refs[i] = ValueRef{s.offset, uint32(len(v))}
		n, err := s.file.WriteAt(v, int64(s.offset))
		s.offset += uint64(n)
		if err != nil {
			return nil, err
		}
		if n != len(v) {
			return nil, io.ErrShortWrite
		}
	}
	return refs, nil
}
func (s *FileValues) Read(ref ValueRef) ([]byte, error) {
	if ref.Offset > uint64(1<<63-1)-uint64(ref.Length) {
		return nil, io.ErrUnexpectedEOF
	}
	v := make([]byte, int(ref.Length))
	_, err := s.file.ReadAt(v, int64(ref.Offset))
	return v, err
}
