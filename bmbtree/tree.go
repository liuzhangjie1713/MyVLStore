package bmbtree

import (
	"errors"
	"sort"
	"sync"
	"sync/atomic"
)

type Tree struct {
	mu      sync.Mutex
	cfg     Config
	values  ValueStore
	current atomic.Pointer[View]
}

// View holds immutable right-spine pages. Arena slots are filled exactly once;
// an old view's private spine always takes precedence over later arena slots.
type View struct {
	state  State
	arenas [MaxHeight][]Page
	spine  [MaxHeight]*Page
	buffer *Page
	values ValueStore
	stats  Stats
	viewID uint64
}

func New(componentID, startSeq uint64, cfg Config, values ValueStore) (*Tree, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if startSeq > ^uint64(0)-cfg.MaxRecords {
		return nil, errors.New("sequence overflow")
	}
	if values == nil {
		values = new(MemoryValues)
	}
	h := hashing{cfg.Algorithm}
	v := &View{values: values}
	v.state = State{Algorithm: cfg.Algorithm, MaxRecords: cfg.MaxRecords, ComponentID: componentID, StartSeq: startSeq, MainRoot: h.sum(nil), BufferRoot: h.empty()[5]}
	q := cfg.MaxRecords / Capacity
	for l := 0; l <= rootLevel(q); l++ {
		count := pageCount(q, leafWidth(l))
		v.arenas[l] = make([]Page, int(count))
		v.stats.PageBytesReserved += count * PageBytes
	}
	v.state.Root = h.component(v.state.MainRoot, v.state.MainMaxKey, v.state.BufferRoot)
	t := &Tree{cfg: cfg, values: values}
	t.current.Store(v)
	return t, nil
}
func (t *Tree) AcquireView() *View { return t.current.Load() }
func (t *Tree) State() State       { return t.AcquireView().State() }
func (v *View) State() State       { return v.state }
func (v *View) Stats() Stats       { return v.stats }
func (v *View) ViewID() uint64     { return v.viewID }
func (v *View) Frozen() bool       { return v.state.RecordCount == v.state.MaxRecords }

func (v *View) page(level int, id uint32) *Page {
	if p := v.spine[level]; p != nil && p.id() == id {
		return p
	}
	return &v.arenas[level][id]
}

func (t *Tree) AppendBatch(records []Record) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	old := t.current.Load()
	if old.Frozen() {
		return ErrFrozen
	}
	if len(records) == 0 {
		return errors.New("empty batch")
	}
	if uint64(len(records)) > t.cfg.MaxRecords-old.state.RecordCount {
		return ErrCapacity
	}
	for i, r := range records {
		if uint64(len(r.Value)) > uint64(^uint32(0)) {
			return errors.New("value exceeds uint32 length")
		}
		if i > 0 && records[i-1].Key.Compare(r.Key) >= 0 || i == 0 && old.state.RecordCount > 0 && old.state.MaxKey.Compare(r.Key) >= 0 {
			return ErrOrder
		}
	}
	// Own inputs while hashing and writing. No index state is changed before all
	// values have been accepted by the store.
	values := make([][]byte, len(records))
	entries := make([]Entry, len(records))
	for i, r := range records {
		values[i] = append([]byte(nil), r.Value...)
		entries[i].Key = r.Key
	}
	h := hashing{t.cfg.Algorithm}
	workers := t.cfg.ValueHashWorkers
	if workers > len(records) {
		workers = len(records)
	}
	if workers == 1 {
		for i := range entries {
			entries[i].ValueHash = h.sum(values[i])
		}
	} else {
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := w; i < len(entries); i += workers {
					entries[i].ValueHash = h.sum(values[i])
				}
			}(w)
		}
		wg.Wait()
	}
	refs, err := t.values.AppendBatch(values)
	if err != nil {
		return err
	}
	if len(refs) != len(entries) {
		return errors.New("ValueStore returned wrong reference count")
	}
	for i := range refs {
		if uint64(refs[i].Length) != uint64(len(values[i])) || refs[i].Offset > ^uint64(0)-uint64(refs[i].Length) {
			return errors.New("invalid ValueStore reference")
		}
		entries[i].Ref = refs[i]
	}

	next := &View{state: old.state, arenas: old.arenas, spine: old.spine, values: t.values, viewID: old.viewID + 1}
	next.stats.PageBytesReserved = old.stats.PageBytesReserved
	var buffer *Page
	if old.buffer != nil {
		buffer = new(Page)
		*buffer = *old.buffer
		next.stats.OldPagesCopied++
	} else {
		buffer = newPage(0, uint32(old.state.RecordCount/Capacity), h)
	}
	var dirty uint32
	q := old.state.RecordCount / Capacity
	for _, e := range entries {
		i := buffer.count()
		buffer.putLeaf(i, e, h, &next.stats)
		dirty |= uint32(1) << uint(i)
		if buffer.count() == Capacity {
			buffer.rehash(dirty, h, &next.stats)
			// The only copy on promotion is into the final contiguous arena;
			// the already computed leaf hash is reused without rehashing.
			next.arenas[0][q] = *buffer
			q++
			next.stats.NewLeafPages++
			buffer = newPage(0, uint32(q), h)
			dirty = 0
		}
	}
	next.state.RecordCount += uint64(len(entries))
	if next.state.RecordCount%Capacity > 0 {
		buffer.rehash(dirty, h, &next.stats)
		next.buffer = buffer
		next.state.BufferRoot = buffer.hash(1)
	} else {
		next.state.BufferRoot = h.empty()[5]
	}
	oldQ := old.state.RecordCount / Capacity
	if q != oldQ {
		// Each changed page is hashed once bottom-up. A large batch may create
		// many new pages, but copies at most one old page per internal level.
		for l := 1; l <= rootLevel(q); l++ {
			childWidth := leafWidth(l - 1)
			children := pageCount(q, childWidth)
			firstChild := oldQ / childWidth
			for id := firstChild / Capacity; id < pageCount(children, Capacity); id++ {
				var p *Page
				start := id * Capacity
				if oldQ > 0 && l <= rootLevel(oldQ) && id < pageCount(oldQ, leafWidth(l)) {
					p = new(Page)
					*p = *old.page(l, uint32(id))
					next.stats.OldPagesCopied++
					if firstChild > start {
						start = firstChild
					}
				} else {
					p = newPage(l, uint32(id), h)
				}
				var changed uint32
				for child := start; child < min64((id+1)*Capacity, children); child++ {
					i := int(child % Capacity)
					count := min64(childWidth, q-child*childWidth) * Capacity
					p.putChild(i, next.page(l-1, uint32(child)), count, h, &next.stats)
					changed |= uint32(1) << uint(i)
				}
				p.rehash(changed, h, &next.stats)
				if q-id*leafWidth(l) >= leafWidth(l) || next.Frozen() {
					next.arenas[l][id] = *p
					next.spine[l] = nil
				} else {
					next.spine[l] = p
				}
			}
		}
		next.state.MainRoot = next.page(rootLevel(q), 0).hash(1)
		next.state.MainMaxKey = next.arenas[0][q-1].key(Capacity - 1)
	}
	if old.state.RecordCount == 0 {
		next.state.MinKey = entries[0].Key
	}
	next.state.MaxKey = entries[len(entries)-1].Key
	next.state.Root = h.component(next.state.MainRoot, next.state.MainMaxKey, next.state.BufferRoot)
	next.stats.ComponentHashes = 1
	t.current.Store(next)
	return nil
}

func (t *Tree) Freeze() (*View, error) {
	v := t.AcquireView()
	if !v.Frozen() {
		return nil, ErrNotFull
	}
	return v, nil
}

func (v *View) entryAt(pos uint64) Entry {
	if pos/Capacity < v.state.RecordCount/Capacity {
		return v.arenas[0][pos/Capacity].entry(int(pos % Capacity))
	}
	return v.buffer.entry(int(pos % Capacity))
}

// lowerBound descends the actual B+Tree routing pages, then searches one leaf.
func (v *View) lowerBound(key Key, strict bool) uint64 {
	match := func(k Key) bool { c := k.Compare(key); return c > 0 || c == 0 && !strict }
	q := v.state.RecordCount / Capacity
	if q > 0 && match(v.state.MainMaxKey) {
		level, id := rootLevel(q), uint32(0)
		for level > 0 {
			p := v.page(level, id)
			i := sort.Search(p.count(), func(i int) bool { return match(p.key(i)) })
			id = id*Capacity + uint32(i)
			level--
		}
		p := v.page(0, id)
		return uint64(id)*Capacity + uint64(sort.Search(Capacity, func(i int) bool { return match(p.key(i)) }))
	}
	if v.buffer == nil {
		return q * Capacity
	}
	return q*Capacity + uint64(sort.Search(v.buffer.count(), func(i int) bool { return match(v.buffer.key(i)) }))
}
func (v *View) GetRef(key Key) (Entry, bool) {
	pos := v.lowerBound(key, false)
	if pos == v.state.RecordCount {
		return Entry{}, false
	}
	e := v.entryAt(pos)
	return e, e.Key == key
}
func (v *View) Get(key Key) (Record, bool, error) {
	e, ok := v.GetRef(key)
	if !ok {
		return Record{}, false, nil
	}
	b, err := v.values.Read(e.Ref)
	return Record{e.Key, b}, true, err
}
func (v *View) RangeRefs(lo, hi Key) ([]Entry, error) {
	if lo.Compare(hi) > 0 {
		return nil, errors.New("invalid range")
	}
	a, b := v.lowerBound(lo, false), v.lowerBound(hi, true)
	out := make([]Entry, 0, b-a)
	for i := a; i < b; i++ {
		out = append(out, v.entryAt(i))
	}
	return out, nil
}
func (v *View) Range(lo, hi Key) ([]Record, error) {
	refs, err := v.RangeRefs(lo, hi)
	if err != nil {
		return nil, err
	}
	out := make([]Record, len(refs))
	for i, e := range refs {
		b, err := v.values.Read(e.Ref)
		if err != nil {
			return nil, err
		}
		out[i] = Record{e.Key, b}
	}
	return out, nil
}
