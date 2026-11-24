package bmb

import "sort"

// A page root (node=1) and a parent slot hash wrapping it (node=32..63)
// have different identities even if they cover the same record positions.
type microRef struct {
	level int
	id    uint32
	node  int
}

const (
	oldMainRoot = -1
	oldTailRoot = -2
)

type consistencyPlan struct {
	old, next State
	sameMain  bool
	knownMain bool
	knownTail bool
	prefix    []microRef
	shared    map[microRef]int // proof index or an already authenticated root
	suffix    []microRef
	keyEnds   []uint64
	keys      map[uint64]Key // indexed by one-past-record position
}

func newConsistencyPlan(old, next State) (*consistencyPlan, error) {
	p := &consistencyPlan{old: old, next: next,
		sameMain: old.RecordCount/Capacity == next.RecordCount/Capacity,
		shared:   make(map[microRef]int), keys: make(map[uint64]Key)}
	for _, s := range [...]State{old, next} {
		if s.RecordCount == 0 {
			continue
		}
		for _, claim := range [...]struct {
			end uint64
			key Key
		}{{1, s.MinKey}, {s.RecordCount, s.MaxKey}, {s.RecordCount / Capacity * Capacity, s.MainMaxKey}} {
			if claim.end == 0 {
				continue
			}
			if key, ok := p.keys[claim.end]; ok && key != claim.key {
				return nil, badProof("conflicting checkpoint boundary keys")
			}
			p.keys[claim.end] = claim.key
		}
	}
	if !p.sameMain && old.RecordCount/Capacity > 0 {
		p.collectOld(rootLevel(old.RecordCount/Capacity), 0, old.RecordCount/Capacity*Capacity, 1, 0, Capacity)
	}
	if m := old.RecordCount % Capacity; m > 0 {
		base := old.RecordCount - m
		if old.Version == CompactTailVersion && m&(m-1) == 0 {
			p.shared[refAt(0, base, leafNode(0, int(m)))] = oldTailRoot
			p.knownTail = true
		} else {
			p.collectOld(0, base, m, 1, 0, Capacity)
		}
	}
	if !p.sameMain {
		p.collectNew(rootLevel(next.RecordCount/Capacity), 0, next.RecordCount/Capacity*Capacity, 1, 0, Capacity)
	}
	// A wholly new Buffer already has an authenticated root in next State.
	if m := next.RecordCount % Capacity; m > 0 && next.RecordCount/Capacity*Capacity < old.RecordCount {
		base := next.RecordCount - m
		if next.Version == CompactTailVersion {
			p.collectTailSuffix(base, int(old.RecordCount-base), int(m))
		} else {
			p.collectNew(0, base, m, 1, 0, Capacity)
		}
	}
	return p, nil
}

// An active compact tail only caches full aligned subtrees. Enumerate the
// maximal ones within the new-only interval, in left-to-right order.
func (p *consistencyPlan) collectTailSuffix(base uint64, start, end int) {
	for start < end {
		width := 1
		for start%(2*width) == 0 && start+2*width <= end {
			width *= 2
		}
		p.suffix = append(p.suffix, refAt(0, base, leafNode(start, width)))
		start += width
	}
}

func childWidth(level int) uint64 {
	if level == 0 {
		return 1
	}
	return recordWidth(level - 1)
}

func refAt(level int, base uint64, node int) microRef {
	return microRef{level, uint32(base / recordWidth(level)), node}
}

// Completely populated old micro subtrees are immutable. Padding in an old
// partial page must instead be expanded, as later records may replace it.
func (p *consistencyPlan) collectOld(level int, base, count uint64, node int, start, size uint64) {
	width := childWidth(level)
	if start*width >= count {
		return
	}
	if (start+size)*width <= count {
		ref := refAt(level, base, node)
		if node == 1 && base == 0 && count == p.old.RecordCount/Capacity*Capacity {
			p.shared[ref], p.knownMain = oldMainRoot, true
		} else {
			p.shared[ref] = len(p.prefix)
			p.prefix = append(p.prefix, ref)
		}
		return
	}
	if size > 1 {
		p.collectOld(level, base, count, node*2, start, size/2)
		p.collectOld(level, base, count, node*2+1, start+size/2, size/2)
		return
	}
	if level > 0 {
		p.collectOld(level-1, base+start*width, count-start*width, 1, 0, Capacity)
	}
}

func (p *consistencyPlan) collectNew(level int, base, count uint64, node int, start, size uint64) {
	width := childWidth(level)
	if start*width >= count {
		return
	}
	if _, ok := p.shared[refAt(level, base, node)]; ok {
		return
	}
	if base+start*width >= p.old.RecordCount {
		// New-only nodes may include padding: their internal slots are not
		// required to reconstruct the old root.
		p.suffix = append(p.suffix, refAt(level, base, node))
		return
	}
	if size > 1 {
		p.collectNew(level, base, count, node*2, start, size/2)
		p.collectNew(level, base, count, node*2+1, start+size/2, size/2)
		return
	}
	if level > 0 {
		end := base + min64((start+1)*width, count)
		if _, known := p.keys[end]; !known {
			p.keyEnds = append(p.keyEnds, end)
			p.keys[end] = Key{} // reserve; generator/verifier supplies the value
		}
		p.collectNew(level-1, base+start*width, min64(width, count-start*width), 1, 0, Capacity)
	}
}

// Wrapper keys are checked by record position, not DFS proof order. Every
// explicit key participates in H(key || childRoot); no unused maxima are sent.
func (p *consistencyPlan) bindKeys(keys []Key) error {
	for i, end := range p.keyEnds {
		p.keys[end] = keys[i]
	}
	ends := make([]uint64, 0, len(p.keys))
	for end := range p.keys {
		ends = append(ends, end)
	}
	sort.Slice(ends, func(i, j int) bool { return ends[i] < ends[j] })
	for i := 1; i < len(ends); i++ {
		if p.keys[ends[i-1]].Compare(p.keys[ends[i]]) >= 0 {
			return badProof("unordered consistency boundary keys")
		}
	}
	return nil
}
