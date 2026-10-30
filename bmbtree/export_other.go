//go:build !linux

package bmbtree

import "os"

func writeFileBuffers(f *os.File, bufs [][]byte) (int64, error) { return writeBuffers(f, bufs) }
