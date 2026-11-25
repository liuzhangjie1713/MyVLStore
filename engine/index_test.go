package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"VLStore/disktable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

func indexEngine(t testing.TB, a model.Algorithm) *Engine {
	t.Helper()
	return indexEngineWithVersion(t, a, bmbtree.ProtocolVersion)
}

func indexEngineWithVersion(t testing.TB, a model.Algorithm, version uint8) *Engine {
	t.Helper()
	cfg := testConfig(t)
	cfg.Algorithm = a
	cfg.BMBVersion = version
	cfg.Flush.NoSync = true
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}
func indexRows(n int) []model.Record {
	rows := make([]model.Record, n)
	for i := range rows {
		rows[i] = model.Record{Key: model.NewKey(uint64(i/17), uint64(i%17)*2), Value: []byte(fmt.Sprintf("record-%d", i))}
	}
	return rows
}
func equalRows(t testing.TB, got, want []model.Record) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("count %d != %d", len(got), len(want))
	}
	for i := range got {
		if got[i].Key != want[i].Key || !bytes.Equal(got[i].Value, want[i].Value) {
			t.Fatalf("row %d differs", i)
		}
	}
}
func selectRows(rows []model.Record, lo, hi model.Key) []model.Record {
	var out []model.Record
	for _, row := range rows {
		if lo.Compare(row.Key) <= 0 && row.Key.Compare(hi) <= 0 {
			out = append(out, row)
		}
	}
	return out
}
func cloneRange(p RangeProof) RangeProof {
	data, _ := json.Marshal(p)
	var out RangeProof
	if err := json.Unmarshal(data, &out); err != nil {
		panic(err)
	}
	return out
}
func cloneConsistency(p ConsistencyProof) ConsistencyProof {
	data, _ := json.Marshal(p)
	var out ConsistencyProof
	if err := json.Unmarshal(data, &out); err != nil {
		panic(err)
	}
	return out
}
func TestGlobalQueriesAndEverySavedCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		algorithm model.Algorithm
		version   uint8
	}{
		{model.SHA256, bmbtree.ProtocolVersion},
		{model.BLAKE3, bmbtree.ProtocolVersion},
		{model.SHA256, bmbtree.CompactTailVersion},
		{model.BLAKE3, bmbtree.CompactTailVersion},
	} {
		t.Run(fmt.Sprintf("hash%d/v%d", tc.algorithm, tc.version), func(t *testing.T) {
			e := indexEngineWithVersion(t, tc.algorithm, tc.version)
			rows := indexRows(1553)
			views := []*Snapshot{e.Snapshot()}
			pos := 0
			for _, end := range []int{1, 31, 32, 70, 95, 96, 97, 130, 191, 192, 250, 287, 288, 358, 384, 594, 768, 769, 1536, 1553} {
				if n, err := e.AppendBatch(rows[pos:end]); err != nil || n != end-pos {
					t.Fatal(n, err)
				}
				views = append(views, e.Snapshot())
				pos = end
			}
			if err := e.WaitFlush(context.Background()); err != nil {
				t.Fatal(err)
			}
			verifier := Verifier{}
			rng := rand.New(rand.NewSource(19))
			for _, view := range views {
				state := view.State()
				if err := state.validate(state.Root); err != nil {
					t.Fatal(err)
				}
				n := int(state.TotalRecords)
				queries := [][2]model.Key{{{}, model.NewKey(1000, 0)}, {model.NewKey(1000, 0), model.NewKey(1001, 0)}, {rows[40].Key, rows[300].Key}}
				for i := 0; i < 8; i++ {
					x, y := rng.Intn(len(rows)), rng.Intn(len(rows))
					if x > y {
						x, y = y, x
					}
					queries = append(queries, [2]model.Key{rows[x].Key, rows[y].Key})
				}
				for _, q := range queries {
					got, p, err := view.ProveRange(q[0], q[1])
					if err != nil {
						t.Fatal(err)
					}
					equalRows(t, got, selectRows(rows[:n], q[0], q[1]))
					if err := verifier.VerifyRange(state.Root, state, q[0], q[1], got, p); err != nil {
						t.Fatal(n, q, err)
					}
					if err := verifier.VerifyRange(state.Root, state, q[0], q[1], got, cloneRange(p)); err != nil {
						t.Fatal("portable proof", err)
					}
					plain, err := view.Range(q[0], q[1])
					if err != nil {
						t.Fatal(err)
					}
					equalRows(t, plain, got)
				}
				for _, key := range []model.Key{{}, rows[40].Key, model.NewKey(0, 1), model.NewKey(1000, 0)} {
					row, found, p, err := view.ProveGet(key)
					if err != nil {
						t.Fatal(err)
					}
					want := selectRows(rows[:n], key, key)
					if found != (len(want) == 1) {
						t.Fatal("membership")
					}
					if found {
						equalRows(t, []model.Record{row}, want)
					}
					if err := verifier.VerifyGet(state.Root, state, key, row, found, p); err != nil {
						t.Fatal(err)
					}
				}
			}
			// Generate consistency from disk-backed frozen components, with old global
			// snapshots retained. No Value File reads are needed in any branch.
			for i, next := range views {
				for _, old := range views[:i+1] {
					before := valueReads(e)
					p, err := next.ProveConsistency(old.State())
					if err != nil {
						t.Fatal(old.Count(), next.Count(), err)
					}
					if valueReads(e) != before {
						t.Fatal("consistency read bodies")
					}
					if err := verifier.VerifyConsistency(old.state.Root, old.State(), next.state.Root, next.State(), cloneConsistency(p)); err != nil {
						t.Fatal(old.Count(), next.Count(), err)
					}
				}
			}
		})
	}
}
func valueReads(e *Engine) uint64 {
	var reads uint64
	for _, file := range e.files {
		reads += file.IOStats().ReadCalls
	}
	return reads
}

func TestCompactTailRejectsMixedComponentVersions(t *testing.T) {
	legacy := indexEngineWithVersion(t, model.SHA256, bmbtree.ProtocolVersion)
	compact := indexEngineWithVersion(t, model.SHA256, bmbtree.CompactTailVersion)
	empty := legacy.State()
	rows := indexRows(int(legacy.State().MaxCompRecords))
	if _, err := compact.AppendBatch(rows); err != nil {
		t.Fatal(err)
	}
	next := compact.State()
	if _, err := compact.Snapshot().ProveConsistency(empty); err == nil {
		t.Fatal("generated a proof across formats from an empty database")
	}
	p := ConsistencyProof{Version: globalProofVersion}
	if (Verifier{}).VerifyConsistency(empty.Root, empty, next.Root, next, p) == nil {
		t.Fatal("accepted an empty history from the padded format")
	}
	if _, err := legacy.AppendBatch(rows); err != nil {
		t.Fatal(err)
	}
	cp, err := localState(legacy.Components()[0].View.Checkpoint())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := frozenDescriptor(0, cp, next); err == nil {
		t.Fatal("accepted a padded frozen component in a compact database")
	}
}
func designRows(n int) []model.Record {
	rows := make([]model.Record, n)
	for i := range rows {
		k := uint64(i/96*100 + i%96 + 1)
		rows[i] = model.Record{Key: model.KeyFromUint64(k), Value: []byte(fmt.Sprint(k))}
	}
	return rows
}
func TestDesignExampleAndFastPaths(t *testing.T) {
	e := indexEngine(t, model.SHA256)
	rows := designRows(594)
	if _, err := e.AppendBatch(rows); err != nil {
		t.Fatal(err)
	}
	if err := e.WaitFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := e.Snapshot()
	lo, hi := model.KeyFromUint64(180), model.KeyFromUint64(320)
	got, p, err := s.ProveRange(lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 133 || p.Frozen.First != 1 || p.Frozen.End != 4 || len(p.Frozen.Index.Data) != 32 || p.Frozen.Parts[1].Partial != nil || p.Active != nil {
		t.Fatal("unexpected canonical example", len(got), p)
	}
	if err := (Verifier{}).VerifyRange(s.state.Root, s.State(), lo, hi, got, p); err != nil {
		t.Fatal(err)
	}
	// Closed files demonstrate the gap result uses only the in-memory directory
	// and MMR, not any component page or body reader.
	for _, file := range e.files {
		file.Close()
	}
	got, p, err = s.ProveRange(model.KeyFromUint64(97), model.KeyFromUint64(100))
	if err != nil || len(got) != 0 || p.Frozen == nil || len(p.Frozen.Parts) != 0 {
		t.Fatal("gap read a component", err)
	}
	if err := (Verifier{}).VerifyRange(s.state.Root, s.State(), model.KeyFromUint64(97), model.KeyFromUint64(100), got, p); err != nil {
		t.Fatal(err)
	}
}
func TestEmptyResultInsideComponentNeedsLocalProof(t *testing.T) {
	e2 := indexEngine(t, model.SHA256)
	sparse := indexRows(114)
	e2.AppendBatch(sparse)
	s2 := e2.Snapshot()
	key := model.NewKey(0, 1)
	result, p, err := s2.ProveRange(key, key)
	if err != nil || len(result) != 0 || p.Frozen == nil || len(p.Frozen.Parts) != 1 || p.Frozen.Parts[0].Partial == nil || p.Frozen.Parts[0].Partial.Result.Proof == nil {
		t.Fatal("missing empty local witness", err)
	}
	if err := (Verifier{}).VerifyRange(s2.state.Root, s2.State(), key, key, result, p); err != nil {
		t.Fatal(err)
	}
	p.Frozen.Parts = nil
	p.Frozen.End = p.Frozen.First
	if (Verifier{}).VerifyRange(s2.state.Root, s2.State(), key, key, result, p) == nil {
		t.Fatal("omitted zero-row component accepted")
	}
}

func TestGlobalRangeTampering(t *testing.T) {
	e := indexEngine(t, model.BLAKE3)
	rows := designRows(594)
	e.AppendBatch(rows)
	s := e.Snapshot()
	lo, hi := model.KeyFromUint64(180), model.KeyFromUint64(320)
	result, p, err := s.ProveRange(lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	mutations := []func(*RangeProof){
		func(p *RangeProof) { p.Version++ }, func(p *RangeProof) { p.Frozen = nil }, func(p *RangeProof) { p.Frozen.Before = nil }, func(p *RangeProof) { p.Frozen.After = nil },
		func(p *RangeProof) { p.Frozen.First++ }, func(p *RangeProof) { p.Frozen.End = ^uint64(0) }, func(p *RangeProof) { p.Frozen.Parts = append(p.Frozen.Parts[:1], p.Frozen.Parts[2:]...) },
		func(p *RangeProof) { p.Frozen.Before.MinKey = model.KeyFromUint64(2) }, func(p *RangeProof) { p.Frozen.After.Root[0] ^= 1 }, func(p *RangeProof) { p.Frozen.Index.Data = append(p.Frozen.Index.Data, make([]byte, 32)...) },
		func(p *RangeProof) { p.Frozen.Parts[0].Partial.Result.RowCount = ^uint64(0) }, func(p *RangeProof) { p.Frozen.Parts[0].Partial.Result.Proof = nil }, func(p *RangeProof) { p.Frozen.Parts[1].Partial = p.Frozen.Parts[0].Partial },
		func(p *RangeProof) { p.Frozen.Parts[1].MainRoot[0] ^= 1 }, func(p *RangeProof) { p.Active = &ResultWitness{} },
	}
	for i, mutate := range mutations {
		bad := cloneRange(p)
		mutate(&bad)
		if (Verifier{}).VerifyRange(s.state.Root, s.State(), lo, hi, result, bad) == nil {
			t.Fatal("accepted proof mutation", i)
		}
	}
	for _, bad := range [][]model.Record{result[1:], append(append([]model.Record(nil), result...), result[0])} {
		if (Verifier{}).VerifyRange(s.state.Root, s.State(), lo, hi, bad, p) == nil {
			t.Fatal("accepted row mutation")
		}
	}
	changed := append([]model.Record(nil), result...)
	changed[0].Value = []byte("changed")
	if (Verifier{}).VerifyRange(s.state.Root, s.State(), lo, hi, changed, p) == nil {
		t.Fatal("accepted changed body")
	}
	fields := []func(*State){func(s *State) { s.TotalRecords++ }, func(s *State) { s.MaxCompRecords += 32 }, func(s *State) { s.MinKey = model.KeyFromUint64(2) }, func(s *State) { s.FrozenMaxKey = model.KeyFromUint64(999) }, func(s *State) { s.MaxKey = model.KeyFromUint64(999) }, func(s *State) { s.ActiveState.ComponentID++ }, func(s *State) { s.FrozenRoot[0] ^= 1 }}
	for i, mutate := range fields {
		bad := s.State()
		mutate(&bad)
		if (Verifier{}).VerifyRange(s.state.Root, bad, lo, hi, result, p) == nil {
			t.Fatal("accepted state mutation", i)
		}
		bad.Root = bad.hash()
		if (Verifier{}).VerifyRange(s.state.Root, bad, lo, hi, result, p) == nil {
			t.Fatal("accepted replacement anchor", i)
		}
	}
	if _, _, err := s.ProveRange(hi, lo); err != ErrInvalidRange {
		t.Fatal(err)
	}
}
func TestBridgeCannotBeDisconnectedFromNewMMR(t *testing.T) {
	e := indexEngine(t, model.SHA256)
	rows := designRows(594)
	e.AppendBatch(rows[:358])
	old := e.State()
	e.AppendBatch(rows[358:])
	next := e.Snapshot()
	p, err := next.ProveConsistency(old)
	if err != nil {
		t.Fatal(err)
	}
	cfg := bmbtree.DefaultConfig()
	cfg.MaxRecords = 96
	other, err := bmbtree.New(4, 288, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	fakeRows := append([]model.Record(nil), rows[288:384]...)
	fakeRows[80].Value = []byte("different new record")
	other.AppendBatch(fakeRows)
	local, err := other.AcquireView().ProveConsistency(old.ActiveState)
	if err != nil {
		t.Fatal(err)
	}
	cp := other.State()
	if err := bmbtree.VerifyConsistency(old.ActiveState.Root, old.ActiveState, cp.Root, cp, local); err != nil {
		t.Fatal("test did not produce a valid local bridge", err)
	}
	bad := cloneConsistency(p)
	bad.Bridge = &BridgeWitness{State: cp, Proof: local}
	if (Verifier{}).VerifyConsistency(old.Root, old, next.state.Root, next.State(), bad) == nil {
		t.Fatal("accepted valid but disconnected local bridge")
	}
	mutations := []func(*ConsistencyProof){func(p *ConsistencyProof) { p.Version++ }, func(p *ConsistencyProof) { p.Index = nil }, func(p *ConsistencyProof) { p.Index.Data[0] ^= 1 }, func(p *ConsistencyProof) { p.Bridge = nil }, func(p *ConsistencyProof) { p.Bridge.State.ComponentID++ }, func(p *ConsistencyProof) { p.Index.Data = p.Index.Data[:64] }, func(p *ConsistencyProof) { p.Index.Data = append(p.Index.Data, make([]byte, 32)...) }, func(p *ConsistencyProof) { p.Active = &bmbtree.ConsistencyProof{Version: 2} }}
	for i, mutate := range mutations {
		bad := cloneConsistency(p)
		mutate(&bad)
		if (Verifier{}).VerifyConsistency(old.Root, old, next.state.Root, next.State(), bad) == nil {
			t.Fatal("accepted consistency mutation", i)
		}
	}
	if (Verifier{}).VerifyConsistency(next.state.Root, next.State(), old.Root, old, p) == nil {
		t.Fatal("accepted rollback")
	}
}
func TestPrepareFailurePublishesNothing(t *testing.T) {
	e := indexEngine(t, model.SHA256)
	rows := designRows(96)
	e.AppendBatch(rows[:70])
	before := e.State()
	path := filepath.Join(e.cfg.Directory, "000002.vlog")
	if err := os.WriteFile(path, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	if n, err := e.AppendBatch(rows[70:]); err == nil || n != 0 {
		t.Fatal(n, err)
	}
	if e.State() != before || e.active.State().RecordCount != 70 {
		t.Fatal("failed preparation changed visible or private index")
	}
	data, _ := os.ReadFile(path)
	if string(data) != "occupied" {
		t.Fatal("overwrote unrelated file")
	}
	os.Remove(path)
	if n, err := e.AppendBatch(rows[70:]); err != nil || n != 26 {
		t.Fatal(n, err)
	}
}
func TestGlobalFlushPreservesProofAndCounters(t *testing.T) {
	e := indexEngine(t, model.SHA256)
	release, entered := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	realFlush := e.flush
	e.flush = func(ctx context.Context, path string, v *bmbtree.View, values *disktable.ValueFile, opts disktable.FlushOptions) (*disktable.BMBTable, error) {
		close(entered)
		<-release
		return realFlush(ctx, path, v, values, opts)
	}
	rows := designRows(114)
	e.AppendBatch(rows[:70])
	old := e.State()
	a := e.Stats()
	e.AppendBatch(rows[70:71])
	b := e.Stats()
	if a.MMRLeafHashes != b.MMRLeafHashes || a.MMRParentHashes != b.MMRParentHashes || a.MMRRootHashes != b.MMRRootHashes || b.EngineRootHashes != a.EngineRootHashes+1 {
		t.Fatal("ordinary batch updated frozen MMR")
	}
	e.AppendBatch(rows[71:])
	<-entered
	s := e.Snapshot()
	got, p, _ := s.ProveRange(rows[60].Key, rows[110].Key)
	cp, _ := s.ProveConsistency(old)
	stats := e.Stats()
	unblock.Do(func() { close(release) })
	if err := e.WaitFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := e.Snapshot()
	again, ap, _ := after.ProveRange(rows[60].Key, rows[110].Key)
	ac, _ := after.ProveConsistency(old)
	if s.State() != after.State() || !reflect.DeepEqual(got, again) || !reflect.DeepEqual(p, ap) || !reflect.DeepEqual(cp, ac) {
		t.Fatal("flush changed global checkpoint/proof")
	}
	if next := e.Stats(); next.EngineRootHashes != stats.EngineRootHashes || next.MMRRootHashes != stats.MMRRootHashes {
		t.Fatal("flush rehashed top index")
	}
	tail, tp, err := after.ProveRange(rows[100].Key, rows[110].Key)
	if err != nil || len(tail) != 11 || tp.Frozen != nil || tp.Active == nil {
		t.Fatal("tail fast path", err)
	}
}
