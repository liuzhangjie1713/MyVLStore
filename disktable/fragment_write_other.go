//go:build !linux

package disktable

import (
	"errors"
	"os"

	"VLStore/model"
)

const fragmentVectorWrites = false

func writeFragmentVectors(*os.File, int64, []byte, []byte, []model.Record, []model.RecordRef) error {
	return errors.ErrUnsupported
}
