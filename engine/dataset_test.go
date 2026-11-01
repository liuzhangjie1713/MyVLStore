package engine

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"VLStore/disktable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

func TestLegacyDatasetManifest(t *testing.T) {
	cfg := testConfig(t)
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	if _, err := e.AppendBatch(indexRows(114)); err != nil {
		t.Fatal(err)
	}
	saved, err := e.SaveDataset(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cfg.Directory, datasetManifestName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "IndexKind")
	data, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	d, err := OpenDataset(cfg.Directory, DatasetOptions{ExpectedRoot: &saved.Root})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.State() != saved {
		t.Fatal("legacy dataset changed checkpoint")
	}
	lo, hi := model.KeyFromUint64(0), model.KeyFromUint64(1000)
	rows, proof, err := d.Snapshot().ProveRange(lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Verifier{}).VerifyRange(saved.Root, saved, lo, hi, rows, proof); err != nil {
		t.Fatal(err)
	}
}

func TestDatasetRoundTrip(t *testing.T) {
	cases := []struct{ k, n int }{{96, 0}, {96, 1}, {96, 31}, {96, 32}, {96, 70}, {96, 95}, {96, 96}, {96, 97}, {96, 288}, {96, 320}, {32, 1025}, {1056, 1055}, {32768, 2500}}
	for _, a := range []model.Algorithm{model.SHA256, model.BLAKE3} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("hash%d/k%d/n%d", a, tc.k, tc.n), func(t *testing.T) {
				cfg := testConfig(t)
				cfg.Memory.Algorithm, cfg.Memory.MaxRecords = a, uint64(tc.k)
				cfg.Flush.NoSync = true
				e, err := Open(cfg)
				if err != nil {
					t.Fatal(err)
				}
				defer e.Close()
				rows := indexRows(tc.n)
				for i := range rows {
					if i%17 == 0 {
						rows[i].Value = nil
					}
				}
				if tc.n == 2500 {
					rows[1200].Value = make([]byte, disktable.ReadChunkBytes+7)
				}
				old := e.State()
				if half := tc.n / 2; half > 0 {
					if _, err := e.AppendBatch(rows[:half]); err != nil {
						t.Fatal(err)
					}
					old = e.State()
				}
				if tc.n > tc.n/2 {
					if _, err := e.AppendBatch(rows[tc.n/2:]); err != nil {
						t.Fatal(err)
					}
				}
				before := e.Snapshot()
				lo, hi := model.Key{}, model.NewKey(10000, 0)
				want, wp, err := before.ProveRange(lo, hi)
				if err != nil {
					t.Fatal(err)
				}
				wc, err := before.ProveConsistency(old)
				if err != nil {
					t.Fatal(err)
				}
				saved, err := e.SaveDataset(context.Background())
				if err != nil || saved != before.State() {
					t.Fatal("save changed state", err)
				}
				if err := e.Close(); err != nil {
					t.Fatal(err)
				}
				activePath := filepath.Join(cfg.Directory, fmt.Sprintf("%06d.vlog", saved.ActiveState.ComponentID))
				activeInfo, err := os.Stat(activePath)
				if err != nil {
					t.Fatal(err)
				}
				if saved.ActiveState.RecordCount > 0 {
					if _, err := os.Stat(filepath.Join(cfg.Directory, fmt.Sprintf("%06d.idx", saved.ActiveState.ComponentID))); !os.IsNotExist(err) {
						t.Fatal("partial component was exported", err)
					}
				}
				d, err := OpenDataset(cfg.Directory, DatasetOptions{ExpectedRoot: &saved.Root, ReadOptions: disktable.BMBOptions{InternalCache: disktable.CacheNone}})
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				if d.State() != saved {
					t.Fatal("reopen changed checkpoint")
				}
				got, gp, err := d.Snapshot().ProveRange(lo, hi)
				if err != nil {
					t.Fatal(err)
				}
				equalRows(t, got, rows)
				if !reflect.DeepEqual(want, got) || !reflect.DeepEqual(wp, gp) {
					t.Fatal("range/proof changed")
				}
				if err := (Verifier{}).VerifyRange(saved.Root, saved, lo, hi, got, gp); err != nil {
					t.Fatal(err)
				}
				gc, err := d.Snapshot().ProveConsistency(old)
				if err != nil || !reflect.DeepEqual(gc, wc) {
					t.Fatal("consistency changed", err)
				}
				if err := (Verifier{}).VerifyConsistency(old.Root, old, saved.Root, saved, gc); err != nil {
					t.Fatal(err)
				}
				queries := [][2]model.Key{{model.NewKey(0, 1), model.NewKey(0, 1)}, {model.Key{}, model.Key{}}, {model.NewKey(1, 0), model.NewKey(4, 20)}, {hi, hi}}
				if len(rows) > 0 {
					queries = append(queries, [2]model.Key{rows[len(rows)-1].Key, rows[len(rows)-1].Key})
				}
				for _, q := range queries {
					got, proof, err := d.Snapshot().ProveRange(q[0], q[1])
					if err != nil {
						t.Fatal(err)
					}
					equalRows(t, got, selectRows(rows, q[0], q[1]))
					if err := (Verifier{}).VerifyRange(saved.Root, saved, q[0], q[1], got, proof); err != nil {
						t.Fatal(err)
					}
				}
				after, _ := os.Stat(activePath)
				if after.Size() != activeInfo.Size() {
					t.Fatal("replay appended to original log")
				}
			})
		}
	}
}

func TestDatasetExcludesUnsavedGrowth(t *testing.T) {
	for _, n := range []int{0, 70, 96, 114} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			cfg := testConfig(t)
			cfg.Flush.NoSync = true
			e, err := Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			rows := indexRows(320)
			if n > 0 {
				if _, err := e.AppendBatch(rows[:n]); err != nil {
					t.Fatal(err)
				}
			}
			saved, err := e.SaveDataset(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.AppendBatch(rows[n:]); err != nil {
				t.Fatal(err)
			}
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			d, err := OpenDataset(cfg.Directory, DatasetOptions{ExpectedRoot: &saved.Root})
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			got, p, err := d.Snapshot().ProveRange(model.Key{}, model.NewKey(1000, 0))
			if err != nil || d.State() != saved {
				t.Fatal(err)
			}
			equalRows(t, got, rows[:n])
			if err := (Verifier{}).VerifyRange(saved.Root, saved, model.Key{}, model.NewKey(1000, 0), got, p); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDatasetSaveReplacementAndFailures(t *testing.T) {
	cfg := testConfig(t) // exercise the default synced save path
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	rows := indexRows(114)
	e.AppendBatch(rows[:70])
	first, err := e.SaveDataset(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.SaveDataset(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(cfg.Directory, datasetManifestName)
	if _, err := e.AppendBatch(rows[70:71]); err != nil {
		t.Fatal(err)
	}
	second, err := e.SaveDataset(context.Background())
	if err != nil || second.TotalRecords != 71 || second.Root == first.Root {
		t.Fatal("save replacement", err)
	}
	before, _ := os.ReadFile(manifestPath)
	sentinel := errors.New("flush failed")
	e.flush = func(context.Context, string, *bmbtree.View, *disktable.ValueFile, disktable.FlushOptions) (*disktable.BMBTable, error) {
		return nil, sentinel
	}
	if _, err := e.AppendBatch(rows[71:]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SaveDataset(context.Background()); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(manifestPath)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("failed save replaced prior manifest")
	}
	if !errors.Is(e.Close(), sentinel) {
		t.Fatal("lost Flush error")
	}
	d, err := OpenDataset(cfg.Directory, DatasetOptions{ExpectedRoot: &second.Root})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.State() != second {
		t.Fatal("prior saved checkpoint lost")
	}
	if _, err := e.SaveDataset(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}

}

func TestDatasetCorruption(t *testing.T) {
	cfg := testConfig(t)
	cfg.Flush.NoSync = true
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rows := indexRows(114)
	e.AppendBatch(rows)
	saved, err := e.SaveDataset(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e.Close()
	manifestPath := filepath.Join(cfg.Directory, datasetManifestName)
	original, _ := os.ReadFile(manifestPath)
	var manifest datasetManifest
	json.Unmarshal(original, &manifest)
	for name, mutate := range map[string]func(*datasetManifest){
		"version":      func(m *datasetManifest) { m.Version++ },
		"root":         func(m *datasetManifest) { m.State.Root[0] ^= 1 },
		"short-active": func(m *datasetManifest) { m.ActiveLogEnd-- },
		"long-active":  func(m *datasetManifest) { m.ActiveLogEnd++ },
		"count":        func(m *datasetManifest) { m.State.TotalRecords++ },
	} {
		t.Run(name, func(t *testing.T) {
			bad := manifest
			mutate(&bad)
			data, _ := json.Marshal(bad)
			os.WriteFile(manifestPath, data, 0600)
			defer os.WriteFile(manifestPath, original, 0600)
			if d, err := OpenDataset(cfg.Directory, DatasetOptions{ExpectedRoot: &saved.Root}); err == nil {
				d.Close()
				t.Fatal("accepted corrupt manifest")
			}
		})
	}
	wrong := saved.Root
	wrong[0] ^= 1
	if d, err := OpenDataset(cfg.Directory, DatasetOptions{ExpectedRoot: &wrong}); err == nil {
		d.Close()
		t.Fatal("accepted wrong anchor")
	}
	paths := []string{"000001.idx", "000001.vlog", "000002.vlog"}
	for _, path := range paths {
		t.Run("missing-"+path, func(t *testing.T) {
			p := filepath.Join(cfg.Directory, path)
			os.Rename(p, p+".away")
			defer os.Rename(p+".away", p)
			if d, err := OpenDataset(cfg.Directory, DatasetOptions{}); err == nil {
				d.Close()
				t.Fatal("accepted missing file")
			}
		})
	}
	activePath := filepath.Join(cfg.Directory, "000002.vlog")
	active, _ := os.ReadFile(activePath)
	for name, mutate := range map[string]func([]byte) []byte{
		"magic":     func(b []byte) []byte { b[0] ^= 1; return b },
		"length":    func(b []byte) []byte { binary.BigEndian.PutUint32(b[8+16:8+20], ^uint32(0)); return b },
		"key":       func(b []byte) []byte { b[8] ^= 1; return b },
		"body":      func(b []byte) []byte { b[8+20] ^= 1; return b },
		"truncated": func(b []byte) []byte { return b[:len(b)-1] },
	} {
		t.Run("active-"+name, func(t *testing.T) {
			os.WriteFile(activePath, mutate(append([]byte(nil), active...)), 0600)
			defer os.WriteFile(activePath, active, 0600)
			if d, err := OpenDataset(cfg.Directory, DatasetOptions{ExpectedRoot: &saved.Root}); err == nil {
				d.Close()
				t.Fatal("accepted corrupt active log")
			}
		})
	}
}

func TestDatasetSaveWaitsForFlush(t *testing.T) {
	cfg := testConfig(t)
	cfg.Flush.NoSync = true
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer func() { unblock.Do(func() { close(release) }); e.Close() }()
	real := e.flush
	e.flush = func(ctx context.Context, path string, v *bmbtree.View, values *disktable.ValueFile, opts disktable.FlushOptions) (*disktable.BMBTable, error) {
		close(entered)
		<-release
		return real(ctx, path, v, values, opts)
	}
	if _, err := e.AppendBatch(indexRows(97)); err != nil {
		t.Fatal(err)
	}
	<-entered
	result := make(chan error, 1)
	go func() { _, err := e.SaveDataset(context.Background()); result <- err }()
	select {
	case err := <-result:
		t.Fatal("save did not wait for Flush", err)
	case <-time.After(20 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(cfg.Directory, datasetManifestName)); !os.IsNotExist(err) {
		t.Fatal("published unfinished dataset", err)
	}
	unblock.Do(func() { close(release) })
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("save did not resume")
	}
	d, err := OpenDataset(cfg.Directory, DatasetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.State() != e.State() {
		t.Fatal("save captured wrong version")
	}
}

func TestDatasetFrozenBodiesRemainLazilyAuthenticated(t *testing.T) {
	cfg := testConfig(t)
	cfg.Flush.NoSync = true
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rows := indexRows(114)
	if _, err := e.AppendBatch(rows); err != nil {
		t.Fatal(err)
	}
	saved, err := e.SaveDataset(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e.Close()
	f, err := os.OpenFile(filepath.Join(cfg.Directory, "000001.vlog"), os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{255}, 8+20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	d, err := OpenDataset(cfg.Directory, DatasetOptions{ExpectedRoot: &saved.Root})
	if err != nil {
		t.Fatal("open unnecessarily scans historical bodies", err)
	}
	defer d.Close()
	row, found, p, err := d.Snapshot().ProveGet(rows[0].Key)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Verifier{}).VerifyGet(saved.Root, saved, rows[0].Key, row, found, p); err == nil {
		t.Fatal("accepted corrupt frozen body")
	}
}
