package engine

import (
	"VLStore/component"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

func (s *Snapshot) ProveGet(key model.Key) (model.Record, bool, RangeProof, error) {
	a, b, err := s.bounds(key, key)
	if err != nil {
		return model.Record{}, false, RangeProof{}, err
	}
	if a > b || b-a > 1 {
		return model.Record{}, false, RangeProof{}, badProof("invalid point component interval")
	}
	p := RangeProof{Version: RangeProofVersion}
	if needsFrozen(s.state, key, key) {
		p.Frozen = &FrozenRangeProof{First: a, End: b}
	}
	var view component.Snapshot
	var cp bmbtree.State
	if p.Frozen != nil && a < b {
		view, cp, err = s.frozenView(a)
		if err != nil {
			return model.Record{}, false, RangeProof{}, err
		}
	} else if needsActive(s.state, key, key) {
		view, cp = s.active, s.state.ActiveState
	}

	var row model.Record
	var found bool
	if view != nil {
		var proof component.Proof
		row, found, proof, err = view.ProveGet(key)
		if err != nil {
			return model.Record{}, false, RangeProof{}, err
		}
		local, err := localRangeProof(proof)
		if err != nil {
			return model.Record{}, false, RangeProof{}, err
		}
		w := ResultWitness{Proof: &local}
		if found {
			p.Version = PointHitProofVersion
			w.RowCount = 1
			if cp.RecordCount == 1 {
				w.Proof = nil // The checkpoint fixes the singleton's entire path.
			}
		}
		if p.Frozen != nil {
			p.Frozen.Parts = []FrozenPart{frozenPart(cp, w)}
		} else {
			p.Active = &w
		}
	}
	if p.Frozen != nil {
		if found {
			p.Frozen.Index, err = s.index.ProveRange(a, b)
		} else {
			err = s.proveFrozenRange(p.Frozen)
		}
		if err != nil {
			return model.Record{}, false, RangeProof{}, err
		}
	}
	return row, found, p, nil
}

func (v Verifier) VerifyGet(root model.Digest, state State, key model.Key, row model.Record, found bool, p RangeProof) error {
	if p.Version != PointHitProofVersion {
		if found {
			return v.VerifyRange(root, state, key, key, []model.Record{row}, p)
		}
		if row.Key != (model.Key{}) || len(row.Value) != 0 {
			return badProof("noncanonical missing point")
		}
		return v.VerifyRange(root, state, key, key, nil, p)
	}
	if !found || row.Key != key || (p.Frozen == nil) == (p.Active == nil) {
		return badProof("invalid point inclusion sections")
	}
	iv := v.indexVerifier()
	if err := state.validateWith(root, iv); err != nil {
		return err
	}
	cp := state.ActiveState
	var w ResultWitness
	if f := p.Frozen; f != nil {
		if f.First >= state.FrozenCount() || f.End != f.First+1 || len(f.Parts) != 1 ||
			f.Parts[0].Partial == nil || f.Before != nil || f.After != nil {
			return badProof("invalid frozen point inclusion")
		}
		part := f.Parts[0]
		partial := part.Partial
		cp = state.frozenPartState(f.First, partial.MinKey, partial.MaxKey, part.MainRoot)
		d := descriptor(f.First, cp)
		if err := validateDescriptor(d, f.First, state); err != nil {
			return err
		}
		if err := iv.VerifyRange(state.indexState(), f.First, f.End, []Descriptor{d}, f.Index); err != nil {
			return badProof("component index point authentication failed")
		}
		w = partial.Result
	} else {
		w = *p.Active
	}
	if key.Compare(cp.MinKey) < 0 || key.Compare(cp.MaxKey) > 0 || w.RowCount != 1 {
		return badProof("invalid component point inclusion")
	}
	if cp.RecordCount == 1 && w.Proof == nil {
		return bmbtree.VerifyGet(cp.Root, cp, key, row, true, bmbtree.RangeProof{Version: bmbtree.PointInclusionProofVersion})
	}
	if w.Proof == nil || w.Proof.Version != bmbtree.PointInclusionProofVersion {
		return badProof("invalid component point inclusion")
	}
	return bmbtree.VerifyGet(cp.Root, cp, key, row, true, *w.Proof)
}
