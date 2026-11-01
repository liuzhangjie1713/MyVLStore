package engine

import (
	"VLStore/internal/mmr"
	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

// A nil local proof denotes full coverage. The verifier derives this mode from
// authenticated bounds and synthesizes BMB's constant full-range proof.
type ResultWitness struct {
	RowCount uint64
	Proof    *bmbtree.RangeProof
}
type FrozenPart struct {
	State  bmbtree.State
	Result ResultWitness
}
type FrozenRangeProof struct {
	First, End    uint64
	Before, After *Descriptor
	Parts         []FrozenPart
	Hashes        []model.Digest
}
type RangeProof struct {
	Version uint8
	Frozen  *FrozenRangeProof
	Active  *ResultWitness
}

func provePart(view memtable.Snapshot, cp bmbtree.State, lo, hi model.Key) ([]model.Record, ResultWitness, error) {
	if covered(lo, hi, cp.MinKey, cp.MaxKey) {
		rows, err := view.Range(cp.MinKey, cp.MaxKey)
		return rows, ResultWitness{RowCount: uint64(len(rows))}, err
	}
	lo, hi = clipped(lo, hi, cp.MinKey, cp.MaxKey)
	rows, proof, err := view.ProveRange(lo, hi)
	if err != nil {
		return nil, ResultWitness{}, err
	}
	var p bmbtree.RangeProof
	switch proof := proof.(type) {
	case bmbtree.RangeProof:
		p = proof
	case *bmbtree.RangeProof:
		if proof == nil {
			return nil, ResultWitness{}, badProof("nil component proof")
		}
		p = *proof
	default:
		return nil, ResultWitness{}, badProof("expected BMB range proof")
	}
	return rows, ResultWitness{RowCount: uint64(len(rows)), Proof: &p}, nil
}
func (s *Snapshot) ProveRange(lo, hi model.Key) ([]model.Record, RangeProof, error) {
	a, b, err := s.bounds(lo, hi)
	if err != nil {
		return nil, RangeProof{}, err
	}
	proof := RangeProof{Version: 1}
	out := make([]model.Record, 0)
	if needsFrozen(s.state, lo, hi) {
		p := &FrozenRangeProof{First: a, End: b}
		first, end := a, b
		if a > 0 {
			d := s.frozen[a-1].desc
			p.Before = &d
			first--
		}
		if b < uint64(len(s.frozen)) {
			d := s.frozen[b].desc
			p.After = &d
			end++
		}
		for i := a; i < b; i++ {
			view, cp, err := s.frozenView(i)
			if err != nil {
				return nil, RangeProof{}, err
			}
			rows, w, err := provePart(view, cp, lo, hi)
			if err != nil {
				return nil, RangeProof{}, err
			}
			out = append(out, rows...)
			p.Parts = append(p.Parts, FrozenPart{State: cp, Result: w})
		}
		p.Hashes, err = s.mmr.ProveRange(first, end)
		if err != nil {
			return nil, RangeProof{}, err
		}
		proof.Frozen = p
	}
	if needsActive(s.state, lo, hi) {
		rows, w, err := provePart(s.active, s.state.ActiveState, lo, hi)
		if err != nil {
			return nil, RangeProof{}, err
		}
		out = append(out, rows...)
		proof.Active = &w
	}
	return out, proof, nil
}
func (s *Snapshot) ProveGet(key model.Key) (model.Record, bool, RangeProof, error) {
	rows, p, err := s.ProveRange(key, key)
	if err != nil {
		return model.Record{}, false, RangeProof{}, err
	}
	if len(rows) == 0 {
		return model.Record{}, false, p, nil
	}
	if len(rows) != 1 {
		return model.Record{}, false, RangeProof{}, badProof("duplicate point")
	}
	return rows[0], true, p, nil
}

type Verifier struct{}

func verifyPart(root model.Digest, cp bmbtree.State, lo, hi model.Key, rows []model.Record, w ResultWitness) error {
	if uint64(len(rows)) != w.RowCount {
		return badProof("wrong result partition")
	}
	var p bmbtree.RangeProof
	if covered(lo, hi, cp.MinKey, cp.MaxKey) {
		if w.Proof != nil || uint64(len(rows)) != cp.RecordCount {
			return badProof("invalid full component result")
		}
		p = bmbtree.RangeProof{Version: 1}
	} else {
		if w.Proof == nil {
			return badProof("missing boundary proof")
		}
		p = *w.Proof
	}
	lo, hi = clipped(lo, hi, cp.MinKey, cp.MaxKey)
	return bmbtree.VerifyRange(root, cp, lo, hi, rows, p)
}
func (Verifier) VerifyRange(root model.Digest, state State, lo, hi model.Key, rows []model.Record, p RangeProof) error {
	if err := state.validate(root); err != nil {
		return err
	}
	if lo.Compare(hi) > 0 || p.Version != 1 {
		return badProof("invalid query or proof version")
	}
	if (p.Frozen != nil) != needsFrozen(state, lo, hi) || (p.Active != nil) != needsActive(state, lo, hi) {
		return badProof("missing or extraneous query section")
	}
	var cursor int
	take := func(n uint64) ([]model.Record, error) {
		if n > uint64(len(rows)-cursor) {
			return nil, badProof("wrong row count")
		}
		out := rows[cursor : cursor+int(n)]
		cursor += int(n)
		return out, nil
	}
	if p.Frozen != nil {
		f := p.Frozen
		c := state.FrozenCount()
		a, b := f.First, f.End
		if a > b || b > c || uint64(len(f.Parts)) != b-a || (f.Before != nil) != (a > 0) || (f.After != nil) != (b < c) {
			return badProof("invalid component interval")
		}
		var leaves []model.Digest
		var previous *Descriptor
		first, end := a, b
		add := func(d Descriptor, index uint64) error {
			if err := d.validate(index, state); err != nil {
				return err
			}
			if previous != nil && previous.MaxKey.Compare(d.MinKey) >= 0 {
				return badProof("unordered component descriptors")
			}
			leaves = append(leaves, d.hash(state.Algorithm))
			previous = &d
			return nil
		}
		if f.Before != nil {
			if f.Before.MaxKey.Compare(lo) >= 0 {
				return badProof("predecessor intersects query")
			}
			if err := add(*f.Before, a-1); err != nil {
				return err
			}
			first--
		}
		for i, part := range f.Parts {
			index := a + uint64(i)
			d, err := frozenDescriptor(index, part.State, state)
			if err != nil {
				return err
			}
			if d.MaxKey.Compare(lo) < 0 || d.MinKey.Compare(hi) > 0 {
				return badProof("selected component outside query")
			}
			if err := add(d, index); err != nil {
				return err
			}
		}
		if f.After != nil {
			if f.After.MinKey.Compare(hi) <= 0 {
				return badProof("successor intersects query")
			}
			if err := add(*f.After, b); err != nil {
				return err
			}
			end++
		}
		if err := mmr.VerifyRange(state.Algorithm, c, first, end, leaves, f.Hashes, state.FrozenRoot); err != nil {
			return badProof("MMR range authentication failed")
		}
		for _, part := range f.Parts {
			segment, err := take(part.Result.RowCount)
			if err != nil {
				return err
			}
			if err := verifyPart(part.State.Root, part.State, lo, hi, segment, part.Result); err != nil {
				return err
			}
		}
	}
	if p.Active != nil {
		segment, err := take(p.Active.RowCount)
		if err != nil {
			return err
		}
		if err := verifyPart(state.ActiveState.Root, state.ActiveState, lo, hi, segment, *p.Active); err != nil {
			return err
		}
	}
	if cursor != len(rows) {
		return badProof("unused result rows")
	}
	for i, row := range rows {
		if row.Key.Compare(lo) < 0 || row.Key.Compare(hi) > 0 || i > 0 && rows[i-1].Key.Compare(row.Key) >= 0 {
			return badProof("unordered or out-of-range result")
		}
	}
	return nil
}
func (v Verifier) VerifyGet(root model.Digest, state State, key model.Key, row model.Record, found bool, p RangeProof) error {
	var rows []model.Record
	if found {
		rows = []model.Record{row}
	} else if row.Key != (model.Key{}) || len(row.Value) != 0 {
		return badProof("noncanonical missing point")
	}
	return v.VerifyRange(root, state, key, key, rows, p)
}

const checkpointBytes = 178 // BMB State fields, excluding Go padding and transport framing
func (w ResultWitness) PayloadBytes() int {
	n := 9
	if w.Proof != nil {
		n += w.Proof.PayloadBytes()
	}
	return n
}
func (p RangeProof) PayloadBytes() int {
	n := 3
	if p.Frozen != nil {
		f := p.Frozen
		n += 18 + 32*len(f.Hashes)
		if f.Before != nil {
			n += 96
		}
		if f.After != nil {
			n += 96
		}
		for _, part := range f.Parts {
			n += checkpointBytes + part.Result.PayloadBytes()
		}
	}
	if p.Active != nil {
		n += p.Active.PayloadBytes()
	}
	return n
}
