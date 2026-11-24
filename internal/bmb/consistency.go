package bmb

const (
	consistencyVersion            uint8 = 2
	compactTailConsistencyVersion uint8 = 3
)

func (s State) consistencyProofVersion() uint8 {
	if s.Version == CompactTailVersion {
		return compactTailConsistencyVersion
	}
	return consistencyVersion
}

// ConsistencyProof shares maximal unchanged micro-tree hashes between both
// reconstructions. Suffix contains new-only hashes. Keys contains only maxima
// needed to wrap expanded child roots into internal slots. The two authenticated
// States determine all positions, hash kinds, traversal order and array lengths.
type ConsistencyProof struct {
	Version uint8
	Prefix  []Digest
	Suffix  []Digest
	Keys    []Key
}

// PayloadBytes excludes array framing, serialization and checkpoint descriptors.
func (p ConsistencyProof) PayloadBytes() int {
	return 1 + 32*(len(p.Prefix)+len(p.Suffix)) + 16*len(p.Keys)
}

func (q *readSession) microHash(ref microRef) (Digest, error) {
	p, err := q.page(ref.level, ref.id)
	if err != nil {
		return Digest{}, err
	}
	return p.hash(ref.node), nil
}

// ProveConsistency reads cached hashes and index boundary keys from the current
// view. Apart from checking old State, it does not recompute tree hashes or read
// values. No historical Buffer or right-spine pages are needed.
func (v *Reader) ProveConsistency(old State) (ConsistencyProof, error) {
	if err := checkState(old); err != nil {
		return ConsistencyProof{}, err
	}
	if !sameComponent(old, v.state) || old.RecordCount > v.state.RecordCount {
		return ConsistencyProof{}, ErrProof
	}
	proof := ConsistencyProof{Version: v.state.consistencyProofVersion()}
	if old.RecordCount == v.state.RecordCount {
		if old != v.state {
			return ConsistencyProof{}, ErrProof
		}
		return proof, nil
	}
	if old.RecordCount == 0 {
		return proof, nil
	}
	plan, err := newConsistencyPlan(old, v.state)
	if err != nil {
		return ConsistencyProof{}, err
	}
	q := v.session()
	for _, ref := range plan.prefix {
		d, err := q.microHash(ref)
		if err != nil {
			return ConsistencyProof{}, err
		}
		proof.Prefix = append(proof.Prefix, d)
	}
	for _, ref := range plan.suffix {
		d, err := q.microHash(ref)
		if err != nil {
			return ConsistencyProof{}, err
		}
		proof.Suffix = append(proof.Suffix, d)
	}
	for _, end := range plan.keyEnds {
		e, err := q.entryAt(end - 1)
		if err != nil {
			return ConsistencyProof{}, err
		}
		proof.Keys = append(proof.Keys, e.Key)
	}
	return proof, nil
}

type compactReader struct {
	plan          *consistencyPlan
	proof         ConsistencyProof
	h             hashing
	empty         [6]Digest
	newView       bool
	suffixPos     int
	sharedSeen    []bool
	knownMainSeen bool
	knownTailSeen bool
}

func (r *compactReader) sharedHash(ref microRef) (Digest, bool) {
	i, ok := r.plan.shared[ref]
	if !ok {
		return Digest{}, false
	}
	switch i {
	case oldMainRoot:
		r.knownMainSeen = r.knownMainSeen || r.newView
		return r.plan.old.MainRoot, true
	case oldTailRoot:
		r.knownTailSeen = r.knownTailSeen || r.newView
		return r.plan.old.BufferRoot, true
	default:
		if r.newView {
			r.sharedSeen[i] = true
		}
		return r.proof.Prefix[i], true
	}
}

func (r *compactReader) suffixHash(ref microRef) (Digest, error) {
	if r.suffixPos >= len(r.plan.suffix) || r.plan.suffix[r.suffixPos] != ref {
		return Digest{}, badProof("missing new-only micro subtree")
	}
	d := r.proof.Suffix[r.suffixPos]
	r.suffixPos++
	return d, nil
}

func (r *compactReader) micro(level int, base, count uint64, node int, start, size uint64, height int) (Digest, error) {
	width := childWidth(level)
	if start*width >= count {
		return r.empty[height], nil
	}
	ref := refAt(level, base, node)
	if d, ok := r.sharedHash(ref); ok {
		return d, nil
	}
	if r.newView && base+start*width >= r.plan.old.RecordCount {
		return r.suffixHash(ref)
	}
	if size > 1 {
		a, err := r.micro(level, base, count, node*2, start, size/2, height-1)
		if err != nil {
			return Digest{}, err
		}
		b, err := r.micro(level, base, count, node*2+1, start+size/2, size/2, height-1)
		if err != nil {
			return Digest{}, err
		}
		return r.h.pair(a, b), nil
	}
	if level == 0 {
		return Digest{}, badProof("missing shared record commitment")
	}
	childCount := min64(width, count-start*width)
	d, err := r.micro(level-1, base+start*width, childCount, 1, 0, Capacity, 5)
	if err != nil {
		return Digest{}, err
	}
	key, ok := r.plan.keys[base+start*width+childCount]
	if !ok {
		return Digest{}, badProof("missing internal boundary key")
	}
	return r.h.slot(key, d), nil
}

func (r *compactReader) tail(base uint64, start, count int) (Digest, error) {
	if count&(count-1) == 0 {
		ref := refAt(0, base, leafNode(start, count))
		if d, ok := r.sharedHash(ref); ok {
			return d, nil
		}
		if r.newView && base+uint64(start) >= r.plan.old.RecordCount {
			return r.suffixHash(ref)
		}
	}
	if count == 1 {
		return Digest{}, badProof("missing shared record commitment")
	}
	split := compactSplit(count)
	left, err := r.tail(base, start, split)
	if err != nil {
		return Digest{}, err
	}
	right, err := r.tail(base, start+split, count-split)
	if err != nil {
		return Digest{}, err
	}
	return r.h.pair(left, right), nil
}

func (r *compactReader) state(s State) error {
	q, m := s.RecordCount/Capacity, s.RecordCount%Capacity
	main, buffer := r.h.sum(nil), r.empty[5]
	var err error
	if r.plan.sameMain {
		main = r.plan.old.MainRoot
	} else if q > 0 {
		main, err = r.micro(rootLevel(q), 0, q*Capacity, 1, 0, Capacity, 5)
		if err != nil {
			return err
		}
	}
	if m > 0 {
		if r.newView && q*Capacity >= r.plan.old.RecordCount {
			buffer = s.BufferRoot // wholly new Buffer cannot alter the prefix
		} else {
			if s.Version == CompactTailVersion {
				buffer, err = r.tail(q*Capacity, 0, int(m))
			} else {
				buffer, err = r.micro(0, q*Capacity, m, 1, 0, Capacity, 5)
			}
			if err != nil {
				return err
			}
		}
	}
	if main != s.MainRoot || buffer != s.BufferRoot {
		return badProof("consistency root mismatch")
	}
	return nil
}

// VerifyConsistency authenticates both States and reconstructs their roots from
// shared micro-tree material. Every transmitted key is committed by an expanded
// parent slot. This proves prefix preservation, not opaque suffix ordering.
func VerifyConsistency(oldRoot Digest, old State, nextRoot Digest, next State, proof ConsistencyProof) error {
	if err := checkStateRoot(oldRoot, old); err != nil {
		return err
	}
	if err := checkStateRoot(nextRoot, next); err != nil {
		return err
	}
	if proof.Version != old.consistencyProofVersion() || !sameComponent(old, next) || old.RecordCount > next.RecordCount {
		return ErrProof
	}
	if old.RecordCount == next.RecordCount || old.RecordCount == 0 {
		if old.RecordCount == next.RecordCount && old != next || len(proof.Prefix)+len(proof.Suffix)+len(proof.Keys) != 0 {
			return ErrProof
		}
		return nil
	}
	if old.MinKey != next.MinKey || old.MaxKey.Compare(next.MaxKey) >= 0 {
		return ErrProof
	}
	plan, err := newConsistencyPlan(old, next)
	if err != nil {
		return err
	}
	if len(proof.Prefix) != len(plan.prefix) || len(proof.Suffix) != len(plan.suffix) || len(proof.Keys) != len(plan.keyEnds) {
		return badProof("wrong compact frontier length")
	}
	if err := plan.bindKeys(proof.Keys); err != nil {
		return err
	}
	h := hashing{old.Algorithm}
	r := compactReader{plan: plan, proof: proof, h: h, empty: h.empty(), sharedSeen: make([]bool, len(plan.prefix))}
	if err := r.state(old); err != nil {
		return err
	}
	r.newView = true
	if err := r.state(next); err != nil {
		return err
	}
	if r.suffixPos != len(proof.Suffix) || plan.knownMain && !r.knownMainSeen || plan.knownTail && !r.knownTailSeen {
		return badProof("unused consistency material")
	}
	for _, seen := range r.sharedSeen {
		if !seen {
			return badProof("shared subtree missing from new root")
		}
	}
	return nil
}
