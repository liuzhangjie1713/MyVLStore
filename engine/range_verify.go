package engine

import (
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

func (b FrozenBoundary) descriptor(position, k uint64) Descriptor {
	return Descriptor{Index: position, ComponentID: position + 1, StartSeq: position * k,
		RecordCount: k, MinKey: b.MinKey, MaxKey: b.MaxKey, Root: b.Root}
}

func (s State) frozenPartState(position uint64, minKey, maxKey model.Key, mainRoot model.Digest) bmbtree.State {
	return s.ActiveState.FrozenState(position+1, position*s.MaxCompRecords, minKey, maxKey, mainRoot)
}

func verifyPart(root model.Digest, cp bmbtree.State, lo, hi model.Key, rows []model.Record, w ResultWitness) error {
	if uint64(len(rows)) != w.RowCount {
		return badProof("wrong result partition")
	}
	var p bmbtree.RangeProof
	if covered(lo, hi, cp.MinKey, cp.MaxKey) {
		if w.Proof != nil || uint64(len(rows)) != cp.RecordCount {
			return badProof("invalid full component result")
		}
		p = bmbtree.RangeProof{Version: cp.RangeProofVersion()}
	} else {
		if w.Proof == nil {
			return badProof("missing boundary proof")
		}
		p = *w.Proof
	}
	lo, hi = clipped(lo, hi, cp.MinKey, cp.MaxKey)
	return bmbtree.VerifyRange(root, cp, lo, hi, rows, p)
}
func (v Verifier) VerifyRange(root model.Digest, state State, lo, hi model.Key, rows []model.Record, p RangeProof) error {
	if err := state.validateWith(root, v.indexVerifier()); err != nil {
		return err
	}
	if lo.Compare(hi) > 0 || p.Version != RangeProofVersion {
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
		count := len(f.Parts)
		if f.Before != nil {
			count++
		}
		if f.After != nil {
			count++
		}
		descriptors := make([]Descriptor, 0, count)
		var previous *Descriptor
		first, end := a, b
		add := func(d Descriptor, index uint64) error {
			if err := validateDescriptor(d, index, state); err != nil {
				return err
			}
			if previous != nil && previous.MaxKey.Compare(d.MinKey) >= 0 {
				return badProof("unordered component descriptors")
			}
			descriptors = append(descriptors, d)
			previous = &d
			return nil
		}
		if f.Before != nil {
			if f.Before.MaxKey.Compare(lo) >= 0 {
				return badProof("predecessor intersects query")
			}
			if err := add(f.Before.descriptor(a-1, state.MaxCompRecords), a-1); err != nil {
				return err
			}
			first--
		}
		type checkedPart struct {
			state bmbtree.State
			rows  []model.Record
		}
		checked := make([]checkedPart, len(f.Parts))
		for i, part := range f.Parts {
			position := a + uint64(i)
			count := state.MaxCompRecords
			if part.Partial != nil {
				if part.Partial.Result.Proof == nil || part.Partial.Result.RowCount > count {
					return badProof("invalid partial component witness")
				}
				count = part.Partial.Result.RowCount
			}
			segment, err := take(count)
			if err != nil {
				return err
			}
			var minKey, maxKey model.Key
			if part.Partial != nil {
				minKey, maxKey = part.Partial.MinKey, part.Partial.MaxKey
			} else {
				minKey, maxKey = segment[0].Key, segment[len(segment)-1].Key
			}
			cp := state.frozenPartState(position, minKey, maxKey, part.MainRoot)
			d := descriptor(position, cp)
			if d.MaxKey.Compare(lo) < 0 || d.MinKey.Compare(hi) > 0 {
				return badProof("selected component outside query")
			}
			if err := add(d, position); err != nil {
				return err
			}
			checked[i] = checkedPart{state: cp, rows: segment}
		}
		if f.After != nil {
			if f.After.MinKey.Compare(hi) <= 0 {
				return badProof("successor intersects query")
			}
			if err := add(f.After.descriptor(b, state.MaxCompRecords), b); err != nil {
				return err
			}
			end++
		}
		if err := v.indexVerifier().VerifyRange(state.indexState(), first, end, descriptors, f.Index); err != nil {
			return badProof("component index range authentication failed")
		}
		for i, part := range checked {
			w := ResultWitness{RowCount: state.MaxCompRecords}
			if partial := f.Parts[i].Partial; partial != nil {
				w = partial.Result
			}
			if err := verifyPart(part.state.Root, part.state, lo, hi, part.rows, w); err != nil {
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
