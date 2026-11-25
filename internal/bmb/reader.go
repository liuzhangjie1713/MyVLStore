package bmb

import (
	"errors"
	"sort"
	"time"

	"VLStore/component"
	"VLStore/model"
)

// PageSource returns immutable pages. Returned storage stays valid for the
// reader's lifetime. Pages permits bounded sequential reads without one syscall
// per page. Implementations must check page identities/counts before exposing
// untrusted file bytes. A source never returns a reusable scratch page.
type PageSource interface {
	Page(level int, id uint32) (*Page, error)
	Pages(level int, first uint32, count int) ([]Page, error)
}

// Reader contains no mutable tree state. Each query owns its page cache.
type Reader struct {
	state  State
	source PageSource
	buffer *Page
	values component.ValueReader
}

func NewReader(state State, source PageSource, values component.ValueReader) (*Reader, error) {
	if err := checkState(state); err != nil {
		return nil, err
	}
	if state.RecordCount != state.MaxRecords || source == nil || values == nil {
		return nil, errors.New("disk reader requires frozen state, pages and values")
	}
	return &Reader{state: state, source: source, values: values}, nil
}
func (r *Reader) State() State                 { return r.state }
func (r *Reader) Frozen() bool                 { return r.state.RecordCount == r.state.MaxRecords }
func (r *Reader) Snapshot() component.Snapshot { return readSnapshot{r} }

// readSnapshot adapts the same native Reader used by memory queries.
type readSnapshot struct{ *Reader }

func (s readSnapshot) Count() uint64                    { return s.state.RecordCount }
func (s readSnapshot) Checkpoint() component.Checkpoint { return s.state }
func (s readSnapshot) ProveGet(key Key) (Record, bool, component.Proof, error) {
	row, found, p, err := s.Reader.ProveGet(key)
	return row, found, p, err
}
func (s readSnapshot) ProveRange(lo, hi Key) ([]Record, component.Proof, error) {
	rows, p, err := s.Reader.ProveRange(lo, hi)
	return rows, p, err
}
func (s readSnapshot) ProveConsistency(old component.Checkpoint) (component.Proof, error) {
	state, ok := checkpointState(old)
	if !ok {
		return nil, badProof("expected BMB checkpoint")
	}
	return s.Reader.ProveConsistency(state)
}

func (v *View) reader() *Reader {
	return &Reader{state: v.state, source: memoryPages{v}, buffer: v.buffer, values: v.values}
}

type memoryPages struct{ v *View }

func (s memoryPages) Page(level int, id uint32) (*Page, error) { return s.v.page(level, id), nil }
func (s memoryPages) Pages(level int, first uint32, count int) ([]Page, error) {
	if level == 0 {
		return s.v.arenas[0][int(first) : int(first)+count], nil
	}
	out := make([]Page, count)
	for i := range out {
		out[i] = *s.v.page(level, first+uint32(i))
	}
	return out, nil
}

type pageKey struct {
	level int
	id    uint32
}

type pagePath [MaxHeight]*Page

type readSession struct {
	r     *Reader
	cache map[pageKey]*Page
}

func (r *Reader) session() *readSession { return &readSession{r: r, cache: make(map[pageKey]*Page)} }
func (q *readSession) page(level int, id uint32) (*Page, error) {
	if level == 0 && uint64(id) == q.r.state.RecordCount/Capacity && q.r.buffer != nil {
		return q.r.buffer, nil
	}
	key := pageKey{level, id}
	if p := q.cache[key]; p != nil {
		return p, nil
	}
	p, err := q.r.source.Page(level, id)
	if err != nil {
		return nil, err
	}
	q.cache[key] = p
	return p, nil
}
func (q *readSession) entryAt(pos uint64) (Entry, error) {
	if pos >= q.r.state.RecordCount {
		return Entry{}, errors.New("record position outside component")
	}
	p, err := q.page(0, uint32(pos/Capacity))
	if err != nil {
		return Entry{}, err
	}
	return p.entry(int(pos % Capacity)), nil
}
func (q *readSession) lowerBound(key Key, strict bool, path *pagePath) (uint64, error) {
	match := func(k Key) bool { c := k.Compare(key); return c > 0 || c == 0 && !strict }
	n := q.r.state.RecordCount
	leaves := n / Capacity
	if leaves > 0 && match(q.r.state.MainMaxKey) {
		level, id := rootLevel(leaves), uint32(0)
		for level > 0 {
			p, err := q.page(level, id)
			if err != nil {
				return 0, err
			}
			if path != nil {
				path[level] = p
			}
			i := sort.Search(p.count(), func(i int) bool { return match(p.key(i)) })
			if i == p.count() {
				return 0, errors.New("invalid routing maximum")
			}
			id = id*Capacity + uint32(i)
			level--
		}
		p, err := q.page(0, id)
		if err != nil {
			return 0, err
		}
		if path != nil {
			path[0] = p
		}
		return uint64(id)*Capacity + uint64(sort.Search(p.count(), func(i int) bool { return match(p.key(i)) })), nil
	}
	if q.r.buffer == nil {
		return leaves * Capacity, nil
	}
	return leaves*Capacity + uint64(sort.Search(q.r.buffer.count(), func(i int) bool { return match(q.r.buffer.key(i)) })), nil
}
func (q *readSession) bounds(lo, hi Key, lowerPath, upperPath *pagePath) (uint64, uint64, error) {
	if lo.Compare(hi) > 0 {
		return 0, 0, ErrInvalidRange
	}
	a, err := q.lowerBound(lo, false, lowerPath)
	if err != nil {
		return 0, 0, err
	}
	b, err := q.lowerBound(hi, true, upperPath)
	if err == nil && (b < a || b > q.r.state.RecordCount) {
		err = errors.New("invalid range positions")
	}
	return a, b, err
}

const scanPages = 256 // at most 1 MiB of page data per sequential read
func (q *readSession) entries(a, b uint64) ([]Entry, error) {
	out := make([]Entry, 0, b-a)
	for pos := a; pos < b; {
		id := uint32(pos / Capacity)
		if p := q.cache[pageKey{0, id}]; p != nil || uint64(id) == q.r.state.RecordCount/Capacity {
			if p == nil {
				p = q.r.buffer
			}
			if p == nil {
				return nil, errors.New("missing buffer")
			}
			end := min64(b, (uint64(id)+1)*Capacity)
			for ; pos < end; pos++ {
				out = append(out, p.entry(int(pos%Capacity)))
			}
			continue
		}
		endID := min64(pageCount(b, Capacity), q.r.state.RecordCount/Capacity)
		count := int(min64(scanPages, endID-uint64(id)))
		for i := 1; i < count; i++ {
			if q.cache[pageKey{0, id + uint32(i)}] != nil {
				count = i
				break
			}
		}
		pages, err := q.r.source.Pages(0, id, count)
		if err != nil {
			return nil, err
		}
		if len(pages) != count {
			return nil, errors.New("short page batch")
		}
		end := min64(b, (uint64(id)+uint64(count))*Capacity)
		for ; pos < end; pos++ {
			out = append(out, pages[pos/Capacity-uint64(id)].entry(int(pos%Capacity)))
		}
	}
	return out, nil
}
func (r *Reader) Get(key Key) (Record, bool, error) {
	q := r.session()
	pos, err := q.lowerBound(key, false, nil)
	if err != nil {
		return Record{}, false, err
	}
	if pos == r.state.RecordCount {
		return Record{}, false, nil
	}
	e, err := q.entryAt(pos)
	if err != nil {
		return Record{}, false, err
	}
	if e.Key != key {
		return Record{}, false, nil
	}
	row, err := r.readRecord(e)
	return row, err == nil, err
}

func (r *Reader) readRecord(e Entry) (Record, error) {
	row, err := r.values.Read(e.Ref)
	if err == nil {
		err = checkRecord(e, row)
	}
	return row, err
}
func (r *Reader) RangeRefs(lo, hi Key) ([]Entry, error) {
	q := r.session()
	a, b, err := q.bounds(lo, hi, nil, nil)
	if err != nil {
		return nil, err
	}
	return q.entries(a, b)
}
func (r *Reader) Range(lo, hi Key) ([]Record, error) {
	q := r.session()
	a, b, err := q.bounds(lo, hi, nil, nil)
	if err != nil {
		return nil, err
	}
	return q.records(a, b)
}

type QueryStats struct{ Locate, IndexScan, ValueRead, Proof time.Duration }

func (q *readSession) records(a, b uint64) ([]Record, error) { return q.recordsMeasured(a, b, nil) }
func (q *readSession) recordsMeasured(a, b uint64, stats *QueryStats) ([]Record, error) {
	var started time.Time
	if stats != nil {
		started = time.Now()
	}
	entries, err := q.entries(a, b)
	if err != nil {
		return nil, err
	}
	if stats != nil {
		stats.IndexScan = time.Since(started)
		started = time.Now()
	}
	out := make([]Record, len(entries))
	if batch, ok := q.r.values.(component.BatchValueReader); ok {
		refs := make([]model.RecordRef, len(entries))
		for i, e := range entries {
			refs[i] = e.Ref
		}
		values, err := batch.ReadBatch(refs)
		if err != nil {
			return nil, err
		}
		if len(values) != len(entries) {
			return nil, errors.New("wrong value batch length")
		}
		for i, e := range entries {
			if err := checkRecord(e, values[i]); err != nil {
				return nil, err
			}
			out[i] = values[i]
		}
	} else {
		for i, e := range entries {
			value, err := q.r.values.Read(e.Ref)
			if err != nil {
				return nil, err
			}
			if err := checkRecord(e, value); err != nil {
				return nil, err
			}
			out[i] = value
		}
	}
	if stats != nil {
		stats.ValueRead = time.Since(started)
	}
	return out, nil
}

// Index placement hints must identify the same complete record as its key.
func checkRecord(e Entry, row Record) error {
	if row.Key != e.Key || e.Ref.Size != uint64(model.RecordHeaderBytes)+uint64(len(row.Value)) {
		return errors.New("index and value record disagree")
	}
	return nil
}

func (v *View) Get(key Key) (Record, bool, error)                  { return v.reader().Get(key) }
func (v *View) RangeRefs(lo, hi Key) ([]Entry, error)              { return v.reader().RangeRefs(lo, hi) }
func (v *View) Range(lo, hi Key) ([]Record, error)                 { return v.reader().Range(lo, hi) }
func (v *View) ProveGet(key Key) (Record, bool, RangeProof, error) { return v.reader().ProveGet(key) }
func (v *View) ProveRange(lo, hi Key) ([]Record, RangeProof, error) {
	return v.reader().ProveRange(lo, hi)
}
func (v *View) ProveConsistency(old State) (ConsistencyProof, error) {
	return v.reader().ProveConsistency(old)
}

var _ component.Snapshot = readSnapshot{}

// ProveRangeWithStats instruments phase wall times for diagnostic experiments.
// Normal queries do not read a clock. Counts of physical I/O require OS tools.
func (v *View) ProveRangeWithStats(lo, hi Key) ([]Record, RangeProof, QueryStats, error) {
	return v.reader().ProveRangeWithStats(lo, hi)
}
