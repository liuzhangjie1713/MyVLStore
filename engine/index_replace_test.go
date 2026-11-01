package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"VLStore/index"
	"VLStore/index/mmr"
	"VLStore/internal/digest"
	"VLStore/internal/testutil"
	"VLStore/model"
)

// A test-only authenticated list uses a different root and full-directory
// proofs to exercise replacement independently of MMR topology and encoding.
type flatFactory struct{}

func (flatFactory) Kind() string { return "test-flat" }
func (flatFactory) New(a model.Algorithm) (index.Index, error) {
	return &flatIndex{flatSnapshot{algorithm: a}}, nil
}
func (flatFactory) Verifier() index.Verifier { return flatVerifier{} }

type flatIndex struct{ flatSnapshot }

func (f *flatIndex) Append(d index.Descriptor) error {
	if d.Index != uint64(len(f.directory)) {
		return index.ErrDescriptor
	}
	f.directory = append(f.directory, d)
	return nil
}
func (f *flatIndex) Snapshot() index.Snapshot { return f.flatSnapshot }

type flatSnapshot struct {
	algorithm model.Algorithm
	directory []index.Descriptor
}

func (f flatSnapshot) State() index.State {
	data := []byte("VLStore/TestFlat/v1")
	for _, d := range f.directory {
		encoded := d.Encode()
		data = append(data, encoded[:]...)
	}
	return index.State{Algorithm: f.algorithm, Count: uint64(len(f.directory)), Root: digest.Sum(f.algorithm, data)}
}
func (f flatSnapshot) Descriptor(i uint64) index.Descriptor { return f.directory[i] }
func (f flatSnapshot) Stats() index.Stats                   { return index.Stats{} }
func (f flatSnapshot) Bounds(lo, hi model.Key) (uint64, uint64, error) {
	if lo.Compare(hi) > 0 {
		return 0, 0, ErrInvalidRange
	}
	a, b := 0, 0
	for a < len(f.directory) && f.directory[a].MaxKey.Compare(lo) < 0 {
		a++
	}
	for b < len(f.directory) && f.directory[b].MinKey.Compare(hi) <= 0 {
		b++
	}
	return uint64(a), uint64(b), nil
}
func (f flatSnapshot) ProveRange(first, end uint64) (index.Proof, error) {
	if first > end || end > uint64(len(f.directory)) {
		return index.Proof{}, index.ErrProof
	}
	data, err := json.Marshal(f.directory)
	return index.Proof{Kind: "test-flat", Version: 1, Data: data}, err
}
func (f flatSnapshot) ProveExtension(old index.State, bridge index.Descriptor) (index.Proof, error) {
	if old.Count >= uint64(len(f.directory)) || f.directory[old.Count] != bridge {
		return index.Proof{}, index.ErrProof
	}
	return f.ProveRange(0, uint64(len(f.directory)))
}

type flatVerifier struct{}

func (flatVerifier) EmptyRoot(a model.Algorithm) (model.Digest, error) {
	return (flatSnapshot{algorithm: a}).State().Root, nil
}
func decodeFlat(state index.State, p index.Proof) (flatSnapshot, error) {
	f := flatSnapshot{algorithm: state.Algorithm}
	if p.Kind != "test-flat" || p.Version != 1 {
		return f, index.ErrProof
	}
	if err := json.Unmarshal(p.Data, &f.directory); err != nil {
		return f, err
	}
	if f.State() != state {
		return f, index.ErrProof
	}
	return f, nil
}
func (flatVerifier) VerifyRange(state index.State, first, end uint64, ds []index.Descriptor, p index.Proof) error {
	f, err := decodeFlat(state, p)
	if err != nil {
		return err
	}
	if first > end || end > state.Count || !slices.Equal(ds, f.directory[first:end]) {
		return index.ErrProof
	}
	return nil
}
func (flatVerifier) VerifyExtension(old, next index.State, bridge index.Descriptor, p index.Proof) error {
	f, err := decodeFlat(next, p)
	if err != nil {
		return err
	}
	if old.Algorithm != next.Algorithm || old.Count >= next.Count || f.directory[old.Count] != bridge {
		return index.ErrProof
	}
	if (flatSnapshot{algorithm: old.Algorithm, directory: f.directory[:old.Count]}).State() != old {
		return index.ErrProof
	}
	return nil
}

func TestReplaceComponentIndexThroughSaveAndReopen(t *testing.T) {
	for _, a := range []model.Algorithm{model.SHA256, model.BLAKE3} {
		cfg := testConfig(t)
		cfg.Index = flatFactory{}
		cfg.Memory.Algorithm = a
		e, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		rows := testutil.OrderedRecords(320, 32)
		if _, err = e.AppendBatch(rows[:70]); err != nil {
			t.Fatal(err)
		}
		old := e.State()
		if _, err = e.AppendBatch(rows[70:]); err != nil {
			t.Fatal(err)
		}
		state, err := e.SaveDataset(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		v := Verifier{Index: flatVerifier{}}
		check := func(s *Snapshot) {
			t.Helper()
			for _, span := range [][2]uint64{{0, 1000}, {17, 191}, {191, 191}, {620, 630}} {
				lo, hi := model.KeyFromUint64(span[0]), model.KeyFromUint64(span[1])
				got, p, err := s.ProveRange(lo, hi)
				if err != nil {
					t.Fatal(err)
				}
				equalRows(t, got, selectRows(rows, lo, hi))
				if err := v.VerifyRange(state.Root, state, lo, hi, got, cloneRange(p)); err != nil {
					t.Fatal(err)
				}
				if p.Frozen != nil && (Verifier{}).VerifyRange(state.Root, state, lo, hi, got, p) == nil {
					t.Fatal("default verifier accepted alternate index")
				}
			}
			p, err := s.ProveConsistency(old)
			if err != nil {
				t.Fatal(err)
			}
			if err := v.VerifyConsistency(old.Root, old, state.Root, state, cloneConsistency(p)); err != nil {
				t.Fatal(err)
			}
		}
		check(e.Snapshot())
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		if d, err := OpenDataset(cfg.Directory, DatasetOptions{ExpectedRoot: &state.Root}); err == nil {
			d.Close()
			t.Fatal("selected scheme from untrusted manifest")
		}
		d, err := OpenDataset(cfg.Directory, DatasetOptions{Index: flatFactory{}, ExpectedRoot: &state.Root})
		if err != nil {
			t.Fatal(err)
		}
		check(d.Snapshot())
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

var errIndexAppend = errors.New("injected index append failure")

type failingFactory struct{ mmr.Factory }

func (f failingFactory) New(a model.Algorithm) (index.Index, error) {
	tree, err := f.Factory.New(a)
	return failingIndex{tree}, err
}

type failingIndex struct{ index.Index }

func (failingIndex) Append(index.Descriptor) error { return errIndexAppend }

func TestIndexFailurePreservesPublishedPrefix(t *testing.T) {
	cfg := testConfig(t)
	cfg.Index = failingFactory{}
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	rows := testutil.OrderedRecords(96, 16)
	if _, err := e.AppendBatch(rows[:70]); err != nil {
		t.Fatal(err)
	}
	before := e.State()
	if n, err := e.AppendBatch(rows[70:]); n != 0 || !errors.Is(err, errIndexAppend) {
		t.Fatal(n, err)
	}
	if e.State() != before {
		t.Fatal("published unaccepted component")
	}
	got, err := e.Snapshot().Range(rows[0].Key, rows[95].Key)
	if err != nil {
		t.Fatal(err)
	}
	equalRows(t, got, rows[:70])
	if _, err := e.AppendBatch(rows[70:]); !errors.Is(err, errIndexAppend) {
		t.Fatal(err)
	}
	if _, err := e.SaveDataset(context.Background()); !errors.Is(err, errIndexAppend) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Directory, "000002.vlog")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("leaked next writer", err)
	}
	if err := e.Close(); !errors.Is(err, errIndexAppend) {
		t.Fatal(err)
	}
}
