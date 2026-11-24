package bmb

import (
	"errors"
	"sort"
	"sync"
	"sync/atomic"

	"VLStore/model"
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
	return NewWithVersion(componentID, startSeq, cfg, values, ProtocolVersion)
}

// NewWithVersion creates a tree with the requested checkpoint format.
func NewWithVersion(componentID, startSeq uint64, cfg Config, values ValueStore, version uint8) (*Tree, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	if !validVersion(version) {
		return nil, errors.New("unsupported BMB checkpoint version")
	}
	if startSeq > ^uint64(0)-cfg.MaxRecords {
		return nil, errors.New("sequence overflow")
	}
	if values == nil {
		values = new(MemoryValues)
	}
	h := hashing{cfg.Algorithm}
	v := &View{values: values}
	v.state = State{Version: version, Algorithm: cfg.Algorithm, MaxRecords: cfg.MaxRecords, ComponentID: componentID, StartSeq: startSeq, MainRoot: h.sum(nil), BufferRoot: h.empty()[5]}
	q := cfg.MaxRecords / Capacity
	for l := 0; l <= rootLevel(q); l++ {
		count := pageCount(q, leafWidth(l))
		v.arenas[l] = make([]Page, int(count))
		v.stats.PageBytesReserved += count * PageBytes
	}
	v.state.Root = h.component(v.state)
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
	return t.appendBatch(records, nil, false)
}

// RestoreBatch rebuilds an index from already stored records, without calling
// ValueStore.AppendBatch. The loader must compare the completed State to its
// saved checkpoint before publishing the restored tree.
func (t *Tree) RestoreBatch(records []Record, refs []RecordRef) error {
	return t.appendBatch(records, refs, true)
}

func (t *Tree) appendBatch(records []Record, existing []RecordRef, replay bool) error {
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
	prepared := NewPreparedBatch(records, t.cfg.Algorithm)
	prepared.Hash(t.cfg.ValueHashWorkers)
	refs := existing
	if !replay {
		var err error
		refs, err = t.values.AppendBatch(prepared.records)
		if err != nil {
			return err
		}
	}
	return t.restorePreparedLocked(old, prepared, refs)
}

// RestorePrepared consumes engine-computed body hashes after the paired log
// write has succeeded. It does not retain the prepared batch or its bodies.
func (t *Tree) RestorePrepared(prepared *PreparedBatch, refs []RecordRef) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	old := t.current.Load()
	if prepared == nil || !prepared.hashed || prepared.algorithm != t.cfg.Algorithm {
		return errors.New("invalid prepared batch")
	}
	if old.Frozen() {
		return ErrFrozen
	}
	if len(prepared.records) == 0 || uint64(len(prepared.records)) > t.cfg.MaxRecords-old.state.RecordCount {
		return ErrCapacity
	}
	if len(prepared.leafHashes) != 0 && prepared.leafFirst != firstFullLeaf(old.state.RecordCount) {
		return errors.New("prepared leaf hashes do not match the active page boundary")
	}
	for i, r := range prepared.records {
		if i > 0 && prepared.records[i-1].Key.Compare(r.Key) >= 0 || i == 0 && old.state.RecordCount > 0 && old.state.MaxKey.Compare(r.Key) >= 0 {
			return ErrOrder
		}
	}
	return t.restorePreparedLocked(old, prepared, refs)
}

func (t *Tree) restorePreparedLocked(old *View, prepared *PreparedBatch, refs []RecordRef) error {
	entries := prepared.entries
	if len(refs) != len(entries) {
		return errors.New("ValueStore returned wrong reference count")
	}
	for i, ref := range refs {
		if ref.Size != uint64(model.RecordHeaderBytes)+uint64(len(prepared.records[i].Value)) || !ref.ValidFor(1<<63-1) {
			return errors.New("invalid ValueStore reference")
		}
		entries[i].Ref = ref
	}
	h := hashing{t.cfg.Algorithm}

	next := &View{state: old.state, arenas: old.arenas, spine: old.spine, values: t.values, viewID: old.viewID + 1}
	next.stats.PageBytesReserved = old.stats.PageBytesReserved
	var q uint64
	if prepared.authWorkers > 0 {
		q = next.appendPreparedLeaves(old, prepared, h)
	} else {
		var buffer *Page
		if old.buffer != nil {
			buffer = new(Page)
			*buffer = *old.buffer
			next.stats.OldPagesCopied++
		} else {
			buffer = newPage(0, uint32(old.state.RecordCount/Capacity), h)
		}
		first := buffer.count()
		compact := next.state.Version == CompactTailVersion
		q = old.state.RecordCount / Capacity
		for _, e := range entries {
			i := buffer.count()
			buffer.putLeaf(i, e, h, &next.stats)
			if buffer.count() == Capacity {
				buffer.rehashLeaf(first, compact, h, &next.stats)
				// The only copy on promotion is into the final contiguous arena;
				// the already computed leaf hash is reused without rehashing.
				next.arenas[0][q] = *buffer
				q++
				next.stats.NewLeafPages++
				buffer = newPage(0, uint32(q), h)
				first = 0
			}
		}
		next.state.RecordCount += uint64(len(entries))
		if next.state.RecordCount%Capacity > 0 {
			next.buffer = buffer
			next.state.BufferRoot = buffer.rehashLeaf(first, compact, h, &next.stats)
		} else {
			next.state.BufferRoot = h.empty()[5]
		}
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
	next.state.Root = h.component(next.state)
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
