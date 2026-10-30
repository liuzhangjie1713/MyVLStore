//go:build linux

package bmbtree

import (
	"io"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

func writeFileBuffers(f *os.File, bufs [][]byte) (int64, error) {
	var total int64
	for len(bufs) > 0 {
		iov := make([]syscall.Iovec, len(bufs))
		for i, b := range bufs {
			iov[i].Base = &b[0]
			iov[i].SetLen(len(b))
		}
		n, _, errno := syscall.Syscall(syscall.SYS_WRITEV, f.Fd(), uintptr(unsafe.Pointer(&iov[0])), uintptr(len(iov)))
		runtime.KeepAlive(bufs)
		runtime.KeepAlive(f)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			return total, errno
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
		total += int64(n)
		for len(bufs) > 0 && n >= uintptr(len(bufs[0])) {
			n -= uintptr(len(bufs[0]))
			bufs = bufs[1:]
		}
		if len(bufs) > 0 && n > 0 {
			bufs[0] = bufs[0][int(n):]
		}
	}
	return total, nil
}
