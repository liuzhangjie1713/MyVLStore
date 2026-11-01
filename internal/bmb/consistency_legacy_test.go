package bmb

// Previous full-page frontier, retained only as a correctness/benchmark baseline.

// legacyCommitment is a full page-subtree root or a binary subtree inside one leaf.
// Its position, size and kind are derived from root-authenticated record counts.
// MaxKey carries a reported block boundary; ordering checks do not independently
// authenticate keys discarded while merging or prove opaque blocks are sorted.
type legacyCommitment struct {
	Hash   Digest
	MaxKey Key
}
type legacyConsistencyProof struct {
	Version uint8
	Prefix  []legacyCommitment
	Suffix  []legacyCommitment
}

func (p legacyConsistencyProof) PayloadBytes() int { return 1 + 48*(len(p.Prefix)+len(p.Suffix)) }

type legacyChunk struct {
	base, size uint64
	level      int
}

// Split at the old/new boundary, at page-subtree boundaries, and into dyadic
// micro-tree nodes within boundary leaves. No raw records or values are sent.
func legacyChunks(lo, hi uint64) []legacyChunk {
	var out []legacyChunk
	for lo < hi {
		found := false
		for l := MaxHeight - 1; l >= 0; l-- {
			size := recordWidth(l)
			if lo%size == 0 && hi-lo >= size {
				out = append(out, legacyChunk{lo, size, l})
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
				out = append(out, legacyChunk{lo, size, -1})
				lo += size
				break
			}
		}
	}
	return out
}

// proveConsistencyLegacy can run from the current view and an old descriptor alone;
// the service does not need to retain historical mutable right-spine pages.
func (v *View) proveConsistencyLegacy(old State) (legacyConsistencyProof, error) {
	if err := checkState(old); err != nil {
		return legacyConsistencyProof{}, err
	}
	if !sameComponent(old, v.state) || old.RecordCount > v.state.RecordCount {
		return legacyConsistencyProof{}, ErrProof
	}
	p := legacyConsistencyProof{Version: 1}
	if old.RecordCount == v.state.RecordCount {
		if old != v.state {
			return legacyConsistencyProof{}, ErrProof
		}
		return p, nil
	}
	makePart := func(specs []legacyChunk) []legacyCommitment {
		out := make([]legacyCommitment, len(specs))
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
			out[i] = legacyCommitment{d, v.entryAt(c.base + c.size - 1).Key}
		}
		return out
	}
	p.Prefix = makePart(legacyChunks(0, old.RecordCount))
	p.Suffix = makePart(legacyChunks(old.RecordCount, v.state.RecordCount))
	return p, nil
}

type legacyConsistencyReader struct {
	h       hashing
	empty   [6]Digest
	specs   []legacyChunk
	commits []legacyCommitment
	pos     int
}

func (r *legacyConsistencyReader) take(base, size uint64, level int) (legacyCommitment, bool) {
	if r.pos < len(r.specs) && r.specs[r.pos] == (legacyChunk{base, size, level}) {
		c := r.commits[r.pos]
		r.pos++
		return c, true
	}
	return legacyCommitment{}, false
}
func (r *legacyConsistencyReader) page(level int, base, count uint64) (legacyCommitment, error) {
	if count == recordWidth(level) {
		if c, ok := r.take(base, count, level); ok {
			return c, nil
		}
	}
	if level == 0 {
		var visit func(uint64, uint64, int) (legacyCommitment, error)
		visit = func(start, size uint64, height int) (legacyCommitment, error) {
			if start >= base+count {
				return legacyCommitment{Hash: r.empty[height]}, nil
			}
			if start+size <= base+count {
				if c, ok := r.take(start, size, -1); ok {
					return c, nil
				}
			}
			if size == 1 {
				return legacyCommitment{}, badProof("missing shared record commitment")
			}
			a, err := visit(start, size/2, height-1)
			if err != nil {
				return legacyCommitment{}, err
			}
			b, err := visit(start+size/2, size/2, height-1)
			if err != nil {
				return legacyCommitment{}, err
			}
			key := a.MaxKey
			if start+size/2 < base+count {
				key = b.MaxKey
			}
			return legacyCommitment{r.h.pair(a.Hash, b.Hash), key}, nil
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
			return legacyCommitment{}, err
		}
		slots[i] = r.h.slot(child.MaxKey, child.Hash)
		last = child.MaxKey
	}
	for n := Capacity; n > 1; n /= 2 {
		for i := 0; i < n/2; i++ {
			slots[i] = r.h.pair(slots[2*i], slots[2*i+1])
		}
	}
	return legacyCommitment{slots[0], last}, nil
}
func (r *legacyConsistencyReader) state(s State) error {
	q, m := s.RecordCount/Capacity, s.RecordCount%Capacity
	main := legacyCommitment{Hash: r.h.sum(nil)}
	var err error
	if q > 0 {
		main, err = r.page(rootLevel(q), 0, q*Capacity)
		if err != nil {
			return err
		}
	}
	buffer := legacyCommitment{Hash: r.empty[5]}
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

// legacyCheckCommitmentKeys checks reported maxima across both frontiers, including
// the old/new boundary. Exact Main maxima remain checked by state reconstruction.
// These checks do not establish the internal ordering of opaque subtree hashes.
func legacyCheckCommitmentKeys(old, next State, p legacyConsistencyProof) error {
	var previous Key
	havePrevious := false
	for _, part := range [...][]legacyCommitment{p.Prefix, p.Suffix} {
		for _, c := range part {
			if c.MaxKey.Compare(next.MinKey) < 0 || c.MaxKey.Compare(next.MaxKey) > 0 {
				return badProof("commitment maximum outside checkpoint bounds")
			}
			if havePrevious && previous.Compare(c.MaxKey) >= 0 {
				return badProof("unordered commitment maxima")
			}
			previous, havePrevious = c.MaxKey, true
		}
	}
	if old.RecordCount > 0 && p.Prefix[len(p.Prefix)-1].MaxKey != old.MaxKey {
		return badProof("prefix last key mismatch")
	}
	if !havePrevious || previous != next.MaxKey {
		return badProof("suffix last key mismatch")
	}
	return nil
}

// verifyConsistencyLegacy authenticates both descriptors against independently trusted
// roots and establishes that the old record sequence is a prefix of the new one.
// Reported block maxima must increase; opaque new subtree ordering and
// cross-client fork detection remain outside this primitive.
func verifyConsistencyLegacy(oldRoot Digest, old State, nextRoot Digest, next State, p legacyConsistencyProof) error {
	if err := checkStateRoot(oldRoot, old); err != nil {
		return err
	}
	if err := checkStateRoot(nextRoot, next); err != nil {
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
	prefix, suffix := legacyChunks(0, old.RecordCount), legacyChunks(old.RecordCount, next.RecordCount)
	if len(p.Prefix) != len(prefix) || len(p.Suffix) != len(suffix) {
		return badProof("wrong consistency frontier length")
	}
	if err := legacyCheckCommitmentKeys(old, next, p); err != nil {
		return err
	}
	h := hashing{old.Algorithm}
	r := legacyConsistencyReader{h: h, empty: h.empty(), specs: prefix, commits: p.Prefix}
	if err := r.state(old); err != nil {
		return err
	}
	r.specs = append(prefix, suffix...)
	r.commits = append(append([]legacyCommitment(nil), p.Prefix...), p.Suffix...)
	r.pos = 0
	return r.state(next)
}
