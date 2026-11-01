package disktable

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"VLStore/internal/bmb"
)

type FlushOptions struct {
	// NoSync is an explicit experimental mode. The default syncs both files and
	// directory entries before reporting successful publication.
	NoSync      bool
	ReadOptions BMBOptions
}

// FlushBMB exports a frozen component without changing its checkpoint or values.
// One engine owns each destination; existing final files are never overwritten.
// On failure the caller retains its memory view. A failure after rename may
// leave a complete final file, but never authorizes dropping the memory view.
func FlushBMB(ctx context.Context, indexPath string, frozen *bmb.View, values *ValueFile, opts FlushOptions) (*BMBTable, error) {
	if frozen == nil || !frozen.Frozen() {
		return nil, bmb.ErrNotFull
	}
	if opts.ReadOptions.ExpectedRoot != nil && *opts.ReadOptions.ExpectedRoot != frozen.State().Root {
		return nil, bmb.ErrIndex
	}
	if opts.ReadOptions.InternalCache > CacheNone {
		return nil, errors.New("invalid disk table options")
	}
	if values == nil {
		return nil, errors.New("flush requires paired ValueFile")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(indexPath); err == nil {
		return nil, fmt.Errorf("index exists: %w", os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	dir := filepath.Dir(indexPath)
	tmp, err := os.CreateTemp(dir, filepath.Base(indexPath)+".tmp-*")
	if err != nil {
		return nil, err
	}
	defer func() { tmp.Close(); os.Remove(tmp.Name()) }()
	if !opts.NoSync {
		if err := values.Sync(); err != nil {
			return nil, err
		}
		if filepath.Dir(values.file.Name()) != dir {
			if err := syncDirectory(filepath.Dir(values.file.Name())); err != nil {
				return nil, err
			}
		}
	}
	if _, err := frozen.WriteIndexFile(tmp); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !opts.NoSync {
		if err := tmp.Sync(); err != nil {
			return nil, err
		}
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), indexPath); err != nil {
		return nil, err
	}
	if !opts.NoSync {
		if err := syncDirectory(dir); err != nil {
			return nil, err
		}
	}
	expected := frozen.State().Root
	readOpts := opts.ReadOptions
	readOpts.ExpectedRoot = &expected
	return OpenBMB(indexPath, values, readOpts)
}
func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
