package engine

import (
	"VLStore/internal/mmr"
	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

type BridgeWitness struct {
	State bmbtree.State
	Proof bmbtree.ConsistencyProof
}
type ConsistencyProof struct {
	Version  uint8
	Active   *bmbtree.ConsistencyProof
	OldPeaks []model.Digest
	Bridge   *BridgeWitness
	Suffix   []model.Digest
}

func consistencyPart(view memtable.Snapshot, old bmbtree.State) (bmbtree.ConsistencyProof, error) {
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
	if old.Algorithm != next.Algorithm || old.MaxCompRecords != next.MaxCompRecords || old.TotalRecords > next.TotalRecords {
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
	if err := old.validate(old.Root); err != nil {
		return ConsistencyProof{}, err
	}
	if err := checkTransition(old, s.state); err != nil {
		return ConsistencyProof{}, err
	}
	p := ConsistencyProof{Version: 1}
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
	var err error
	p.OldPeaks, err = s.mmr.BlockHashes(0, c1)
	if err != nil {
		return ConsistencyProof{}, err
	}
	oldRoot, err := mmr.Root(s.state.Algorithm, c1, p.OldPeaks)
	if err != nil || oldRoot != old.FrozenRoot {
		return ConsistencyProof{}, badProof("unrelated frozen prefix")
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
	p.Suffix, err = s.mmr.BlockHashes(c1+1, c2)
	if err != nil {
		return ConsistencyProof{}, err
	}
	return p, nil
}
func (Verifier) VerifyConsistency(oldRoot model.Digest, old State, nextRoot model.Digest, next State, p ConsistencyProof) error {
	if err := old.validate(oldRoot); err != nil {
		return err
	}
	if err := next.validate(nextRoot); err != nil {
		return err
	}
	if err := checkTransition(old, next); err != nil {
		return err
	}
	if p.Version != 1 {
		return badProof("unsupported consistency version")
	}
	if old.TotalRecords == 0 || old.TotalRecords == next.TotalRecords {
		if p.Active != nil || p.Bridge != nil || len(p.OldPeaks)+len(p.Suffix) != 0 {
			return badProof("extraneous empty/same consistency material")
		}
		return nil
	}
	c1, c2 := old.FrozenCount(), next.FrozenCount()
	if c1 == c2 {
		if old.FrozenRoot != next.FrozenRoot || old.FrozenMaxKey != next.FrozenMaxKey || p.Active == nil || p.Bridge != nil || len(p.OldPeaks)+len(p.Suffix) != 0 {
			return badProof("invalid active transition")
		}
		return bmbtree.VerifyConsistency(old.ActiveState.Root, old.ActiveState, next.ActiveState.Root, next.ActiveState, *p.Active)
	}
	if p.Active != nil || p.Bridge == nil {
		return badProof("missing or extraneous bridge")
	}
	d, err := frozenDescriptor(c1, p.Bridge.State, next)
	if err != nil {
		return err
	}
	if err := bmbtree.VerifyConsistency(old.ActiveState.Root, old.ActiveState, d.Root, p.Bridge.State, p.Bridge.Proof); err != nil {
		return err
	}
	if err := mmr.Extend(old.Algorithm, c1, c2, p.OldPeaks, old.FrozenRoot, d.hash(old.Algorithm), p.Suffix, next.FrozenRoot); err != nil {
		return badProof("MMR extension authentication failed")
	}
	return nil
}
func (p ConsistencyProof) PayloadBytes() int {
	n := 3 + 32*(len(p.OldPeaks)+len(p.Suffix))
	if p.Active != nil {
		n += p.Active.PayloadBytes()
	}
	if p.Bridge != nil {
		n += checkpointBytes + p.Bridge.Proof.PayloadBytes()
	}
	return n
}
