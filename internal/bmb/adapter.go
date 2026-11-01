package bmb

import (
	"VLStore/component"
	"VLStore/memtable"
)

const Kind = "bmbtree"

func (s State) Kind() string             { return Kind }
func (s State) FormatVersion() uint8     { return s.Version }
func (s State) RootDigest() Digest       { return s.Root }
func (s State) Count() uint64            { return s.RecordCount }
func (s State) Bounds() (Key, Key, bool) { return s.MinKey, s.MaxKey, s.RecordCount != 0 }

func (p RangeProof) FormatVersion() uint8       { return p.Version }
func (p ConsistencyProof) FormatVersion() uint8 { return p.Version }

// Snapshot adapts the immutable native View to the engine-wide contract.
func (t *Tree) Snapshot() component.Snapshot { return snapshot{t.AcquireView()} }

type snapshot struct{ *View }

func (s snapshot) Count() uint64                    { return s.state.RecordCount }
func (s snapshot) Checkpoint() component.Checkpoint { return s.state }
func (s snapshot) ProveGet(key Key) (Record, bool, component.Proof, error) {
	row, found, p, err := s.View.ProveGet(key)
	return row, found, p, err
}
func (s snapshot) ProveRange(lo, hi Key) ([]Record, component.Proof, error) {
	rows, p, err := s.View.ProveRange(lo, hi)
	return rows, p, err
}
func (s snapshot) ProveConsistency(old component.Checkpoint) (component.Proof, error) {
	state, ok := checkpointState(old)
	if !ok {
		return nil, badProof("expected BMB checkpoint")
	}
	return s.View.ProveConsistency(state)
}

// Verifier has no Tree, View or ValueStore reference. Descriptors/proofs are
// type-checked before delegating to the native independently anchored verifier.
type Verifier struct{}

func (Verifier) VerifyGet(root Digest, cp component.Checkpoint, key Key, row Record, found bool, proof component.Proof) error {
	state, ok := checkpointState(cp)
	p, proofOK := rangeProof(proof)
	if !ok || !proofOK {
		return badProof("expected BMB checkpoint and range proof")
	}
	return VerifyGet(root, state, key, row, found, p)
}
func (Verifier) VerifyRange(root Digest, cp component.Checkpoint, lo, hi Key, rows []Record, proof component.Proof) error {
	state, ok := checkpointState(cp)
	p, proofOK := rangeProof(proof)
	if !ok || !proofOK {
		return badProof("expected BMB checkpoint and range proof")
	}
	return VerifyRange(root, state, lo, hi, rows, p)
}
func (Verifier) VerifyConsistency(oldRoot Digest, oldCP component.Checkpoint, nextRoot Digest, nextCP component.Checkpoint, proof component.Proof) error {
	old, oldOK := checkpointState(oldCP)
	next, nextOK := checkpointState(nextCP)
	p, proofOK := consistencyProof(proof)
	if !oldOK || !nextOK || !proofOK {
		return badProof("expected BMB checkpoints and consistency proof")
	}
	return VerifyConsistency(oldRoot, old, nextRoot, next, p)
}

func checkpointState(cp component.Checkpoint) (State, bool) {
	switch s := cp.(type) {
	case State:
		return s, true
	case *State:
		if s != nil {
			return *s, true
		}
	}
	return State{}, false
}
func rangeProof(proof component.Proof) (RangeProof, bool) {
	switch p := proof.(type) {
	case RangeProof:
		return p, true
	case *RangeProof:
		if p != nil {
			return *p, true
		}
	}
	return RangeProof{}, false
}
func consistencyProof(proof component.Proof) (ConsistencyProof, bool) {
	switch p := proof.(type) {
	case ConsistencyProof:
		return p, true
	case *ConsistencyProof:
		if p != nil {
			return *p, true
		}
	}
	return ConsistencyProof{}, false
}

var (
	_ memtable.MemTable       = (*Tree)(nil)
	_ component.Snapshot      = snapshot{}
	_ component.Checkpoint    = State{}
	_ component.Proof         = RangeProof{}
	_ component.Proof         = ConsistencyProof{}
	_ component.Verifier      = Verifier{}
	_ component.IndexExporter = snapshot{}
)
