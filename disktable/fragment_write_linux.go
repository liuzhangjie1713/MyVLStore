//go:build linux

package disktable

import (
	"io"
	"math/bits"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"VLStore/model"
)

const fragmentVectorWrites = true

// writeFragmentVectors gathers borrowed bodies with the pre-encoded headers.
// The file and all buffers stay live until the last syscall returns.
func writeFragmentVectors(file *os.File, offset int64, header, headers []byte, rows []model.Record, refs []model.RecordRef) error {
	conn, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var writeErr error
	err = conn.Control(func(fd uintptr) {
		writeErr = writeFragmentAt(fd, offset, header, headers, rows, refs)
	})
	if err != nil {
		return err
	}
	return writeErr
}

func writeFragmentAt(fd uintptr, offset int64, header, headers []byte, rows []model.Record, refs []model.RecordRef) error {
	var storage [1024]syscall.Iovec // Linux IOV_MAX
	vectors := storage[:0]
	appendBuffer := func(data []byte) {
		if len(data) != 0 {
			v := syscall.Iovec{Base: &data[0]}
			v.SetLen(len(data))
			vectors = append(vectors, v)
		}
	}
	appendBuffer(header)
	recordOffset := uint64(offset) + FragmentHeaderBytes
	for i, row := range rows {
		if len(vectors)+2 > cap(vectors) {
			end, err := pwriteVectors(fd, vectors, offset)
			if err != nil {
				return err
			}
			offset, vectors = end, vectors[:0]
		}
		appendBuffer(headers[i*model.RecordHeaderBytes : (i+1)*model.RecordHeaderBytes])
		appendBuffer(row.Value)
		size := model.RecordHeaderBytes + uint64(len(row.Value))
		refs[i] = model.RecordRef{Offset: recordOffset, Size: size}
		recordOffset += size
	}
	_, err := pwriteVectors(fd, vectors, offset)
	return err
}

func pwriteVectors(fd uintptr, vectors []syscall.Iovec, offset int64) (int64, error) {
	for len(vectors) != 0 {
		// Linux splits the offset into two unsigned longs in the raw ABI.
		hi := uintptr(uint64(offset) >> (bits.UintSize - 1) >> 1)
		n, _, errno := syscall.Syscall6(syscall.SYS_PWRITEV, fd, uintptr(unsafe.Pointer(&vectors[0])),
			uintptr(len(vectors)), uintptr(offset), hi, 0)
		runtime.KeepAlive(vectors)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			return offset, os.NewSyscallError("pwritev", errno)
		}
		if n == 0 {
			return offset, io.ErrShortWrite
		}
		offset += int64(n)
		for len(vectors) != 0 && n >= uintptr(vectors[0].Len) {
			n -= uintptr(vectors[0].Len)
			vectors = vectors[1:]
		}
		if len(vectors) != 0 && n != 0 {
			v := &vectors[0]
			v.Base = (*byte)(unsafe.Add(unsafe.Pointer(v.Base), n))
			v.SetLen(int(v.Len) - int(n))
		}
	}
	return offset, nil
}
