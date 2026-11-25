package engine

import (
	"VLStore/component"
	"VLStore/index"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

const (
	RangeProofVersion    uint8 = 3
	PointHitProofVersion uint8 = 4
)

// A nil local proof denotes full coverage.
type ResultWitness struct {
	RowCount uint64
	Proof    *bmbtree.RangeProof
}
type FrozenPart struct {
	MainRoot model.Digest
	Partial  *PartialFrozenPart `json:",omitempty"`
}
type PartialFrozenPart struct {
	MinKey, MaxKey model.Key
	Result         ResultWitness
}

// FrozenBoundary contains the fields not implied by position and component size.
type FrozenBoundary struct {
	MinKey, MaxKey model.Key
	Root           model.Digest
}
type FrozenRangeProof struct {
	First, End    uint64
	Before, After *FrozenBoundary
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
	p, err := localRangeProof(proof)
	if err != nil {
		return nil, ResultWitness{}, err
	}
	return rows, ResultWitness{RowCount: uint64(len(rows)), Proof: &p}, nil
}

func localRangeProof(proof component.Proof) (bmbtree.RangeProof, error) {
	switch p := proof.(type) {
	case bmbtree.RangeProof:
		return p, nil
	case *bmbtree.RangeProof:
		if p != nil {
			return *p, nil
		}
	}
	return bmbtree.RangeProof{}, badProof("expected BMB range proof")
}

func frozenPart(cp bmbtree.State, w ResultWitness) FrozenPart {
	p := FrozenPart{MainRoot: cp.MainRoot}
	if w.Proof != nil {
		p.Partial = &PartialFrozenPart{MinKey: cp.MinKey, MaxKey: cp.MaxKey, Result: w}
	}
	return p
}

func (s *Snapshot) proveFrozenRange(p *FrozenRangeProof) error {
	first, end := p.First, p.End
	if first > 0 {
		first--
		d := s.index.Descriptor(first)
		p.Before = &FrozenBoundary{MinKey: d.MinKey, MaxKey: d.MaxKey, Root: d.Root}
	}
	if end < uint64(len(s.frozen)) {
		d := s.index.Descriptor(end)
		p.After = &FrozenBoundary{MinKey: d.MinKey, MaxKey: d.MaxKey, Root: d.Root}
		end++
	}
	var err error
	p.Index, err = s.index.ProveRange(first, end)
	return err
}
func (s *Snapshot) ProveRange(lo, hi model.Key) ([]model.Record, RangeProof, error) {
	a, b, err := s.bounds(lo, hi)
	if err != nil {
		return nil, RangeProof{}, err
	}
	proof := RangeProof{Version: RangeProofVersion}
	out := make([]model.Record, 0)
	if needsFrozen(s.state, lo, hi) {
		p := &FrozenRangeProof{First: a, End: b}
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
			p.Parts = append(p.Parts, frozenPart(cp, w))
		}
		if err := s.proveFrozenRange(p); err != nil {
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
			n += 64
		}
		if f.After != nil {
			n += 64
		}
		for _, part := range f.Parts {
			n += 33 // MainRoot and partial flag.
			if part.Partial != nil {
				n += 32 + part.Partial.Result.PayloadBytes()
			}
		}
	}
	if p.Active != nil {
		n += p.Active.PayloadBytes()
	}
	return n
}
