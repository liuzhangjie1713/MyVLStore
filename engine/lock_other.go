//go:build !linux

package engine

import (
	"errors"
	"os"
)

func lockDirectory(string) (*os.File, error) {
	return nil, errors.New("writable database directory locks currently require Linux")
}
