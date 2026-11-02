package disktable

import "VLStore/model"

// FragmentScratch belongs to the foreground writer, across component files.
// It must not be shared by concurrent writes. Files never retain this object.
type FragmentScratch struct {
	buf     []byte
	refs    []model.RecordRef
	headers []byte
}

func (s *FragmentScratch) Release() {
	if cap(s.buf) > ReadChunkBytes {
		s.buf = nil
	}
	if cap(s.refs) > ReadChunkBytes/16 {
		s.refs = nil
	}
	if cap(s.headers) > ReadChunkBytes {
		s.headers = nil
	}
	s.buf, s.refs, s.headers = s.buf[:0], s.refs[:0], s.headers[:0]
}
