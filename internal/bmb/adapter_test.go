package bmb

import (
	"errors"
	"testing"

	"VLStore/memtable"
)

type foreignCheckpoint struct{ memtable.Checkpoint }
type foreignProof struct{ memtable.Proof }

func TestAdapterRejectsForeignAndNilInputs(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxRecords = 32
	tree, err := New(1, 0, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.AppendBatch([]Record{{Key: KeyFromUint64(1), Value: []byte("a")}}); err != nil {
		t.Fatal(err)
	}
	view := tree.AcquireView()
	state := view.State()
	rows, proof, err := view.ProveRange(KeyFromUint64(1), KeyFromUint64(1))
	if err != nil {
		t.Fatal(err)
	}
	verifier := Verifier{}
	if err := verifier.VerifyRange(state.Root, &state, KeyFromUint64(1), KeyFromUint64(1), rows, &proof); err != nil {
		t.Fatal(err)
	}
	var nilState *State
	for _, cp := range []memtable.Checkpoint{nil, nilState, foreignCheckpoint{state}} {
		if !errors.Is(verifier.VerifyRange(state.Root, cp, KeyFromUint64(1), KeyFromUint64(1), rows, proof), ErrProof) {
			t.Fatal("accepted invalid checkpoint type")
		}
		if _, err := tree.Snapshot().ProveConsistency(cp); !errors.Is(err, ErrProof) {
			t.Fatal("accepted foreign old checkpoint")
		}
	}
	var nilRange *RangeProof
	for _, p := range []memtable.Proof{nil, nilRange, foreignProof{proof}, ConsistencyProof{Version: consistencyVersion}} {
		if !errors.Is(verifier.VerifyRange(state.Root, state, KeyFromUint64(1), KeyFromUint64(1), rows, p), ErrProof) {
			t.Fatal("accepted invalid proof type")
		}
	}
	if !errors.Is(verifier.VerifyConsistency(state.Root, state, state.Root, state, proof), ErrProof) {
		t.Fatal("range proof accepted as consistency proof")
	}
}
