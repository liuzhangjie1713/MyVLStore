package engine

import (
	"VLStore/component"
	"VLStore/index"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

type BridgeWitness struct {
	State bmbtree.State
	Proof bmbtree.ConsistencyProof
}
type ConsistencyProof struct {
	Version uint8
	Active  *bmbtree.ConsistencyProof
	Index   *index.Proof
	Bridge  *BridgeWitness
}

func consistencyPart(view component.Snapshot, old bmbtree.State) (bmbtree.ConsistencyProof, error) {
	proof, err := view.ProveConsistency(old)
	if err != nil {
		return bmbtree.ConsistencyProof{}, err
	}
	switch p := proof.(type) {
	case bmbtree.ConsistencyProof:
		return p, nil
	case *bmbtree.ConsistencyProof:
		if p != nil {
			return *p, nil
		}
	}
	return bmbtree.ConsistencyProof{}, badProof("expected BMB consistency proof")
}
func checkTransition(old, next State) error {
	if old.Algorithm != next.Algorithm || old.MaxCompRecords != next.MaxCompRecords ||
		old.ActiveState.Version != next.ActiveState.Version || old.TotalRecords > next.TotalRecords {
		return badProof("incompatible checkpoint transition")
	}
	if old.TotalRecords == next.TotalRecords {
		if old.Root != next.Root {
			return badProof("changed history at same count")
		}
	} else if old.TotalRecords > 0 && (old.MinKey != next.MinKey || old.MaxKey.Compare(next.MaxKey) >= 0) {
		return badProof("inconsistent global bounds")
	}
	return nil
}
func (s *Snapshot) ProveConsistency(old State) (ConsistencyProof, error) {
	if err := old.validateWith(old.Root, s.verifier); err != nil {
		return ConsistencyProof{}, err
	}
	if err := checkTransition(old, s.state); err != nil {
		return ConsistencyProof{}, err
	}
	p := ConsistencyProof{Version: globalProofVersion}
	if old.TotalRecords == 0 || old.TotalRecords == s.state.TotalRecords {
		return p, nil
	}
	c1, c2 := old.FrozenCount(), s.state.FrozenCount()
	if c1 == c2 {
		if old.FrozenRoot != s.state.FrozenRoot || old.FrozenMaxKey != s.state.FrozenMaxKey {
			return ConsistencyProof{}, badProof("changed frozen prefix")
		}
		local, err := consistencyPart(s.active, old.ActiveState)
		if err != nil {
			return ConsistencyProof{}, err
		}
		p.Active = &local
		return p, nil
	}
	view, cp, err := s.frozenView(c1)
	if err != nil {
		return ConsistencyProof{}, err
	}
	local, err := consistencyPart(view, old.ActiveState)
	if err != nil {
		return ConsistencyProof{}, err
	}
	p.Bridge = &BridgeWitness{State: cp, Proof: local}
	proof, err := s.index.ProveExtension(old.indexState(), descriptor(c1, cp))
	if err != nil {
		return ConsistencyProof{}, err
	}
	p.Index = &proof

	return p, nil
}
func (v Verifier) VerifyConsistency(oldRoot model.Digest, old State, nextRoot model.Digest, next State, p ConsistencyProof) error {
	if err := old.validateWith(oldRoot, v.indexVerifier()); err != nil {
		return err
	}
	if err := next.validateWith(nextRoot, v.indexVerifier()); err != nil {
		return err
	}
	if err := checkTransition(old, next); err != nil {
		return err
	}
	if p.Version != globalProofVersion {
		return badProof("unsupported consistency version")
	}
	if old.TotalRecords == 0 || old.TotalRecords == next.TotalRecords {
		if p.Active != nil || p.Bridge != nil || p.Index != nil {
			return badProof("extraneous empty/same consistency material")
		}
		return nil
	}
	c1, c2 := old.FrozenCount(), next.FrozenCount()
	if c1 == c2 {
		if old.FrozenRoot != next.FrozenRoot || old.FrozenMaxKey != next.FrozenMaxKey || p.Active == nil || p.Bridge != nil || p.Index != nil {
			return badProof("invalid active transition")
		}
		return bmbtree.VerifyConsistency(old.ActiveState.Root, old.ActiveState, next.ActiveState.Root, next.ActiveState, *p.Active)
	}
	if p.Active != nil || p.Bridge == nil || p.Index == nil {
		return badProof("missing or extraneous bridge")
	}
	d, err := frozenDescriptor(c1, p.Bridge.State, next)
	if err != nil {
		return err
	}
	if err := bmbtree.VerifyConsistency(old.ActiveState.Root, old.ActiveState, d.Root, p.Bridge.State, p.Bridge.Proof); err != nil {
		return err
	}
	if err := v.indexVerifier().VerifyExtension(old.indexState(), next.indexState(), d, *p.Index); err != nil {
		return badProof("component index extension authentication failed")
	}
	return nil
}
func (p ConsistencyProof) PayloadBytes() int {
	n := 3
	if p.Index != nil {
		n += p.Index.PayloadBytes()
	}
	if p.Active != nil {
		n += p.Active.PayloadBytes()
	}
	if p.Bridge != nil {
		n += checkpointBytes + p.Bridge.Proof.PayloadBytes()
	}
	return n
}
