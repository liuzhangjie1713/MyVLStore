package disktable

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"VLStore/component"
	"VLStore/internal/bmb"
	"VLStore/model"
)

var ErrIndex = bmb.ErrIndex

type InternalCache uint8

const (
	CacheTop InternalCache = iota // root and its next internal level
	CacheAll
	CacheNone
)

type BMBOptions struct {
	InternalCache   InternalCache
	Cache           *PageCache    // optional shared budget for pinned and LRU internal pages
	PerRecordValues bool          // experiment control: hide the batch-read capability
	ExpectedRoot    *model.Digest // optional independently accepted root
}

type IndexIOStats struct{ ReadCalls, ReadBytes, CacheHits, PinnedBytes uint64 }

type BMBTable struct {
	*bmb.Reader
	source    *diskPages
	closeOnce sync.Once
	closeErr  error
}

func (t *BMBTable) Close() error {
	t.closeOnce.Do(func() { t.closeErr = t.source.file.Close(); t.source.cache.removeSource(t.source.id) })
	return t.closeErr
}
func (t *BMBTable) IOStats() IndexIOStats {
	return IndexIOStats{t.source.readCalls.Load(), t.source.readBytes.Load(), t.source.hits.Load(), t.source.pinnedBytes}
}

type singleValues struct{ component.ValueReader }

var sourceID atomic.Uint64

type diskPages struct {
	file                       *os.File
	state                      bmb.State
	levels                     []bmb.LevelLayout
	pinned                     [bmb.MaxHeight][]bmb.Page
	cache                      *PageCache
	id                         uint64
	readCalls, readBytes, hits atomic.Uint64
	pinnedBytes                uint64
}

// OpenBMB opens a frozen index. The supplied ValueReader remains caller-owned.
// Close must run after all table queries/snapshots have finished.
func OpenBMB(path string, values component.ValueReader, opts BMBOptions) (*BMBTable, error) {
	if values == nil || opts.InternalCache > CacheNone {
		return nil, errors.New("invalid disk table options")
	}
	f, err := os.Open(path)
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
	if info.Size() < bmb.PageBytes {
		return nil, bmb.ErrIndex
	}
	var footer [bmb.PageBytes]byte
	if _, err = f.ReadAt(footer[:], info.Size()-bmb.PageBytes); err != nil {
		return nil, err
	}
	state, levels, err := bmb.ParseFooter(footer[:], info.Size())
	if err != nil {
		return nil, err
	}
	if opts.ExpectedRoot != nil && *opts.ExpectedRoot != state.Root {
		return nil, fmt.Errorf("%w: trusted root mismatch", bmb.ErrIndex)
	}
	source := &diskPages{file: f, state: state, levels: levels, cache: opts.Cache, id: sourceID.Add(1)}
	defer func() {
		if !ok {
			source.cache.removeSource(source.id)
		}
	}()
	// Include footer I/O in open statistics; hot query deltas exclude it.
	source.readCalls.Store(1)
	source.readBytes.Store(bmb.PageBytes)
	top := len(levels) - 1
	// Prioritize roots when a shared budget cannot pin every requested level.
	for l := top; l >= 1; l-- {
		if opts.InternalCache == CacheNone || opts.InternalCache == CacheTop && l < top-1 {
			continue
		}
		if !source.cache.reservePinned(source.id, int(levels[l].Pages)) {
			continue
		}
		pages := make([]bmb.Page, int(levels[l].Pages))
		for first := 0; first < len(pages); {
			count := len(pages) - first
			if count > 256 {
				count = 256
			}
			if err := source.readPages(l, uint32(first), pages[first:first+count]); err != nil {
				return nil, err
			}
			first += count
		}
		source.pinned[l] = pages
		source.pinnedBytes += uint64(len(pages)) * bmb.PageBytes
	}
	root, err := source.Page(top, 0)
	if err != nil {
		return nil, err
	}
	if bmb.PageRoot(root) != state.MainRoot || bmb.PageMaxKey(root) != state.MainMaxKey {
		return nil, bmb.ErrIndex
	}
	if opts.PerRecordValues {
		values = singleValues{values}
	}
	reader, err := bmb.NewReader(state, source, values)
	if err != nil {
		return nil, err
	}
	ok = true
	return &BMBTable{Reader: reader, source: source}, nil
}
func (s *diskPages) Page(level int, id uint32) (*bmb.Page, error) {
	if level < 0 || level >= len(s.levels) || uint64(id) >= s.levels[level].Pages {
		return nil, bmb.ErrIndex
	}
	if pages := s.pinned[level]; pages != nil {
		s.hits.Add(1)
		return &pages[id], nil
	}
	key := cacheKey{s.id, level, id}
	if level > 0 {
		if p := s.cache.get(key); p != nil {
			s.hits.Add(1)
			return p, nil
		}
	}
	return s.loadPage(level, id, key, new(bmb.Page))
}
func (s *diskPages) loadPage(level int, id uint32, key cacheKey, p *bmb.Page) (*bmb.Page, error) {
	if err := s.readRaw(p[:], int64(s.levels[level].Offset)+int64(id)*bmb.PageBytes); err != nil {
		return nil, err
	}
	if err := bmb.ValidateDiskPage(p, s.state, level, id); err != nil {
		return nil, err
	}
	if level > 0 {
		s.cache.put(key, p)
	}
	return p, nil
}
func (s *diskPages) Pages(level int, first uint32, count int) ([]bmb.Page, error) {
	if count <= 0 || count > 256 {
		return nil, bmb.ErrIndex
	}
	pages := make([]bmb.Page, count)
	if err := s.readPages(level, first, pages); err != nil {
		return nil, err
	}
	return pages, nil
}
func (s *diskPages) readPages(level int, first uint32, pages []bmb.Page) error {
	if level < 0 || level >= len(s.levels) || uint64(first)+uint64(len(pages)) > s.levels[level].Pages {
		return bmb.ErrIndex
	}
	// One buffer gives one contiguous ReadAt, followed by copies into typed pages.
	// This stays portable and avoids unsafe lifetime/alignment assumptions.
	data := make([]byte, len(pages)*bmb.PageBytes)
	if err := s.readRaw(data, int64(s.levels[level].Offset)+int64(first)*bmb.PageBytes); err != nil {
		return err
	}
	for i := range pages {
		copy(pages[i][:], data[i*bmb.PageBytes:(i+1)*bmb.PageBytes])
		if err := bmb.ValidateDiskPage(&pages[i], s.state, level, first+uint32(i)); err != nil {
			return err
		}
	}
	return nil
}
func (s *diskPages) readRaw(dst []byte, offset int64) error {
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
