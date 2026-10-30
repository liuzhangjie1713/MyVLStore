package bmbtree

// Commitment is a full page-subtree root or a binary subtree inside one leaf.
// Its position, size and kind are derived from the two trusted record counts.
type Commitment struct {
	Hash   Digest
	MaxKey Key
}
type ConsistencyProof struct {
	Version uint8
	Prefix  []Commitment
	Suffix  []Commitment
}

func (p ConsistencyProof) PayloadBytes() int { return 1 + 48*(len(p.Prefix)+len(p.Suffix)) }

type chunk struct {
	base, size uint64
	level      int
}

// Split at the old/new boundary, at page-subtree boundaries, and into dyadic
// micro-tree nodes within boundary leaves. No raw records or values are sent.
func chunks(lo, hi uint64) []chunk {
	var out []chunk
	for lo < hi {
		found := false
		for l := MaxHeight - 1; l >= 0; l-- {
			size := recordWidth(l)
			if lo%size == 0 && hi-lo >= size {
				out = append(out, chunk{lo, size, l})
				lo += size
				found = true
				break
			}
		}
		if found {
			continue
		}
		for size := uint64(16); size > 0; size /= 2 {
			if lo%size == 0 && hi-lo >= size {
				out = append(out, chunk{lo, size, -1})
				lo += size
				break
			}
		}
	}
	return out
}

// ProveConsistency can run from the current view and an old descriptor alone;
// the service does not need to retain historical mutable right-spine pages.
func (v *View) ProveConsistency(old State) (ConsistencyProof, error) {
	if err := checkState(old); err != nil {
		return ConsistencyProof{}, err
	}
	if !sameComponent(old, v.state) || old.RecordCount > v.state.RecordCount {
		return ConsistencyProof{}, ErrProof
	}
	p := ConsistencyProof{Version: 1}
	if old.RecordCount == v.state.RecordCount {
		if old != v.state {
			return ConsistencyProof{}, ErrProof
		}
		return p, nil
	}
	makePart := func(specs []chunk) []Commitment {
		out := make([]Commitment, len(specs))
		for i, c := range specs {
			var d Digest
			if c.level >= 0 {
				d = v.page(c.level, uint32(c.base/c.size)).hash(1)
			} else {
				var page *Page
				if c.base/Capacity < v.state.RecordCount/Capacity {
					page = v.page(0, uint32(c.base/Capacity))
				} else {
					page = v.buffer
				}
				node := int(Capacity/c.size + (c.base%Capacity)/c.size)
				d = page.hash(node)
			}
			out[i] = Commitment{d, v.entryAt(c.base + c.size - 1).Key}
		}
		return out
	}
	p.Prefix = makePart(chunks(0, old.RecordCount))
	p.Suffix = makePart(chunks(old.RecordCount, v.state.RecordCount))
	return p, nil
}

type consistencyReader struct {
	h       hashing
	empty   [6]Digest
	specs   []chunk
	commits []Commitment
	pos     int
}

func (r *consistencyReader) take(base, size uint64, level int) (Commitment, bool) {
	if r.pos < len(r.specs) && r.specs[r.pos] == (chunk{base, size, level}) {
		c := r.commits[r.pos]
		r.pos++
		return c, true
	}
	return Commitment{}, false
}
func (r *consistencyReader) page(level int, base, count uint64) (Commitment, error) {
	if count == recordWidth(level) {
		if c, ok := r.take(base, count, level); ok {
			return c, nil
		}
	}
	if level == 0 {
		var visit func(uint64, uint64, int) (Commitment, error)
		visit = func(start, size uint64, height int) (Commitment, error) {
			if start >= base+count {
				return Commitment{Hash: r.empty[height]}, nil
			}
			if start+size <= base+count {
				if c, ok := r.take(start, size, -1); ok {
					return c, nil
				}
			}
			if size == 1 {
				return Commitment{}, badProof("missing shared record commitment")
			}
			a, err := visit(start, size/2, height-1)
			if err != nil {
				return Commitment{}, err
			}
			b, err := visit(start+size/2, size/2, height-1)
			if err != nil {
				return Commitment{}, err
			}
			key := a.MaxKey
			if start+size/2 < base+count {
				key = b.MaxKey
			}
			return Commitment{r.h.pair(a.Hash, b.Hash), key}, nil
		}
		return visit(base, Capacity, 5)
	}
	width := recordWidth(level - 1)
	valid := int(pageCount(count, width))
	var slots [Capacity]Digest
	var last Key
	for i := 0; i < valid; i++ {
		child, err := r.page(level-1, base+uint64(i)*width, min64(width, count-uint64(i)*width))
		if err != nil {
			return Commitment{}, err
		}
		slots[i] = r.h.slot(child.MaxKey, child.Hash)
		last = child.MaxKey
	}
	for n := Capacity; n > 1; n /= 2 {
		for i := 0; i < n/2; i++ {
			slots[i] = r.h.pair(slots[2*i], slots[2*i+1])
		}
	}
	return Commitment{slots[0], last}, nil
}
func (r *consistencyReader) state(s State) error {
	q, m := s.RecordCount/Capacity, s.RecordCount%Capacity
	main := Commitment{Hash: r.h.sum(nil)}
	var err error
	if q > 0 {
		main, err = r.page(rootLevel(q), 0, q*Capacity)
		if err != nil {
			return err
		}
	}
	buffer := Commitment{Hash: r.empty[5]}
	if m > 0 {
		buffer, err = r.page(0, q*Capacity, m)
		if err != nil {
			return err
		}
	}
	if main.Hash != s.MainRoot || main.MaxKey != s.MainMaxKey || buffer.Hash != s.BufferRoot {
		return badProof("consistency root mismatch")
	}
	if s.RecordCount > 0 {
		last := main.MaxKey
		if m > 0 {
			last = buffer.MaxKey
		}
		if last != s.MaxKey {
			return badProof("consistency last key mismatch")
		}
	}
	if r.pos != len(r.commits) {
		return badProof("unused consistency material")
	}
	return nil
}

// VerifyConsistency establishes that the old record sequence is a prefix of
// the new one, under the fixed shape and accepted descriptors. New subtree
// contents/order and cross-client fork detection are outside this primitive.
func VerifyConsistency(old, next State, p ConsistencyProof) error {
	if err := checkState(old); err != nil {
		return err
	}
	if err := checkState(next); err != nil {
		return err
	}
	if p.Version != 1 || !sameComponent(old, next) || old.RecordCount > next.RecordCount {
		return ErrProof
	}
	if old.RecordCount == next.RecordCount {
		if old != next || len(p.Prefix) != 0 || len(p.Suffix) != 0 {
			return ErrProof
		}
		return nil
	}
	if old.RecordCount > 0 && (old.MinKey != next.MinKey || old.MaxKey.Compare(next.MaxKey) >= 0) {
		return ErrProof
	}
	prefix, suffix := chunks(0, old.RecordCount), chunks(old.RecordCount, next.RecordCount)
	if len(p.Prefix) != len(prefix) || len(p.Suffix) != len(suffix) {
		return badProof("wrong consistency frontier length")
	}
	h := hashing{old.Algorithm}
	r := consistencyReader{h: h, empty: h.empty(), specs: prefix, commits: p.Prefix}
	if err := r.state(old); err != nil {
		return err
	}
	r.specs = append(prefix, suffix...)
	r.commits = append(append([]Commitment(nil), p.Prefix...), p.Suffix...)
	r.pos = 0
	return r.state(next)
}
