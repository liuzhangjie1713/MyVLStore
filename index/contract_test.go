package index_test

import (
	"encoding/json"
	"errors"
	"testing"

	"VLStore/index"
	"VLStore/index/mmr"
	"VLStore/model"
)

func TestIndexContract(t *testing.T) {
	// Register future implementations here to run the same directory/proof cases.
	for _, factory := range []index.Factory{mmr.Factory{}} {
		for _, algorithm := range []model.Algorithm{model.SHA256, model.BLAKE3} {
			tree, err := factory.New(algorithm)
			if err != nil {
				t.Fatal(err)
			}
			verifier := factory.Verifier()
			views := []index.Snapshot{tree.Snapshot()}
			for i := uint64(0); i < 65; i++ {
				d := index.Descriptor{Index: i, ComponentID: i + 1, StartSeq: i * 32, RecordCount: 32, MinKey: model.KeyFromUint64(i * 100), MaxKey: model.KeyFromUint64(i*100 + 62)}
				d.Root[0] = byte(i)
				if err := tree.Append(d); err != nil {
					t.Fatal(err)
				}
				views = append(views, tree.Snapshot())
			}
			for n, view := range views {
				if view.State().Count != uint64(n) {
					t.Fatal("snapshot changed")
				}
				for first := uint64(0); first <= uint64(n); first += 7 {
					end := min(uint64(n), first+11)
					var descriptors []index.Descriptor
					for i := first; i < end; i++ {
						descriptors = append(descriptors, view.Descriptor(i))
					}
					proof, err := view.ProveRange(first, end)
					if err != nil {
						t.Fatal(err)
					}
					data, err := json.Marshal(proof)
					if err != nil {
						t.Fatal(err)
					}
					var roundTrip index.Proof
					if err := json.Unmarshal(data, &roundTrip); err != nil {
						t.Fatal(err)
					}
					if err := verifier.VerifyRange(view.State(), first, end, descriptors, roundTrip); err != nil {
						t.Fatal(n, first, end, err)
					}
					roundTrip.Data = append(roundTrip.Data, make([]byte, 32)...)
					if !errors.Is(verifier.VerifyRange(view.State(), first, end, descriptors, roundTrip), index.ErrProof) {
						t.Fatal("extra proof material accepted")
					}
					proof.Kind = "foreign"
					if !errors.Is(verifier.VerifyRange(view.State(), first, end, descriptors, proof), index.ErrProof) {
						t.Fatal("foreign scheme accepted")
					}
				}
				if n == 0 {
					continue
				}
				for oldCount := 0; oldCount < n; oldCount += 5 {
					old := views[oldCount].State()
					bridge := view.Descriptor(uint64(oldCount))
					p, err := view.ProveExtension(old, bridge)
					if err != nil {
						t.Fatal(err)
					}
					if err := verifier.VerifyExtension(old, view.State(), bridge, p); err != nil {
						t.Fatal(err)
					}
					bridge.Root[0] ^= 1
					if verifier.VerifyExtension(old, view.State(), bridge, p) == nil {
						t.Fatal("disconnected bridge accepted")
					}
					if _, err := view.ProveExtension(old, bridge); err == nil {
						t.Fatal("foreign bridge generated")
					}
				}
			}
			before := tree.Snapshot().State()
			if err := tree.Append(tree.Snapshot().Descriptor(0)); err == nil || before != tree.Snapshot().State() {
				t.Fatal("failed append changed index")
			}
			view := tree.Snapshot()
			for _, query := range []struct{ lo, hi, first, end uint64 }{{0, 0, 0, 1}, {63, 99, 1, 1}, {100, 162, 1, 2}, {0, 9999, 0, 65}, {9999, 10000, 65, 65}} {
				a, b, err := view.Bounds(model.KeyFromUint64(query.lo), model.KeyFromUint64(query.hi))
				if err != nil || a != query.first || b != query.end {
					t.Fatal("directory bounds", query, a, b, err)
				}
			}
			if _, _, err := view.Bounds(model.KeyFromUint64(2), model.KeyFromUint64(1)); err == nil {
				t.Fatal("reversed bounds accepted")
			}
		}
	}
}
