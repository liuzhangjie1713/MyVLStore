package engine

import (
	"VLStore/component"
	"VLStore/index"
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
	Index         index.Proof
}
type RangeProof struct {
	Version uint8
	Frozen  *FrozenRangeProof
	Active  *ResultWitness
}

func provePart(view component.Snapshot, cp bmbtree.State, lo, hi model.Key) ([]model.Record, ResultWitness, error) {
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
	proof := RangeProof{Version: globalProofVersion}
	out := make([]model.Record, 0)
	if needsFrozen(s.state, lo, hi) {
		p := &FrozenRangeProof{First: a, End: b}
		first, end := a, b
		if a > 0 {
			d := s.index.Descriptor(a - 1)
			p.Before = &d
			first--
		}
		if b < uint64(len(s.frozen)) {
			d := s.index.Descriptor(b)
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
		p.Index, err = s.index.ProveRange(first, end)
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
		n += 18 + f.Index.PayloadBytes()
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
