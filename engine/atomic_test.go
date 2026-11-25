package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"VLStore/disktable"
	"VLStore/index"
	"VLStore/index/mmr"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

type batchObserverFactory struct {
	mmr.Factory
	observe func(index.Descriptor) error
}

type batchObserverIndex struct {
	index.Index
	observe func(index.Descriptor) error
}

func (f batchObserverFactory) New(a model.Algorithm) (index.Index, error) {
	i, err := f.Factory.New(a)
	return &batchObserverIndex{Index: i, observe: f.observe}, err
}

func (i *batchObserverIndex) Append(d index.Descriptor) error {
	if err := i.observe(d); err != nil {
		return err
	}
	return i.Index.Append(d)
}

func TestCrossComponentBatchPublishesOnlyOnce(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	cfg := testConfig(t)
	cfg.Index = batchObserverFactory{observe: func(index.Descriptor) error {
		once.Do(func() { close(entered); <-release })
		return nil
	}}
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	rows := indexRows(320)
	if _, err := e.AppendBatch(rows[:70]); err != nil {
		t.Fatal(err)
	}
	before := e.Snapshot()
	done := make(chan error, 1)
	go func() { _, err := e.AppendBatchWithOptions(rows[70:], WriteOptions{Sync: true}); done <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not reach the component boundary")
	}
	if e.State() != before.State() || len(e.Components()) != 1 || e.Components()[0].View.Count() != 70 {
		t.Fatal("private component leaked into public reads")
	}
	assertAtomicHistory(t, e.Snapshot(), rows[:70])
	unblock.Do(func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if e.Stats().EngineRootHashes != 3 { // initial empty state and two batches
		t.Fatal("published more than once per batch")
	}
	assertAtomicHistory(t, e.Snapshot(), rows)
	assertAtomicHistory(t, before, rows[:70])
}

func TestLaterComponentFailureDoesNotAcceptBatchPrefix(t *testing.T) {
	sentinel := errors.New("second component failed")
	cfg := testConfig(t)
	cfg.Index = batchObserverFactory{observe: func(d index.Descriptor) error {
		if d.Index == 1 {
			return sentinel
		}
		return nil
	}}
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	rows := indexRows(320)
	e.AppendBatch(rows[:70])
	before := e.State()
	if n, err := e.AppendBatch(rows[70:]); n != 0 || !errors.Is(err, sentinel) {
		t.Fatal(n, err)
	}
	if e.State() != before {
		t.Fatal("accepted a component prefix of a failed batch")
	}
	assertAtomicHistory(t, e.Snapshot(), rows[:70])
	if _, err := e.AppendBatch(rows[70:]); !errors.Is(err, sentinel) {
		t.Fatal("did not fence a partially advanced writer", err)
	}
}

func TestSyncFailureDoesNotPublishAndOutcomeMayBeWholeBatch(t *testing.T) {
	cfg := testConfig(t)
	var e *Engine
	cfg.Index = batchObserverFactory{observe: func(index.Descriptor) error {
		// The complete first fragment exists, but its subsequent Sync must fail.
		return e.activeValues.Close()
	}}
	var err error
	e, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	var unblock sync.Once
	defer e.Close()
	defer unblock.Do(func() { close(release) })
	realFlush := e.flush
	e.flush = func(ctx context.Context, path string, v *bmbtree.View, values *disktable.ValueFile, opts disktable.FlushOptions) (*disktable.BMBTable, error) {
		<-release
		return realFlush(ctx, path, v, values, opts)
	}
	rows := indexRows(114)
	// The final fragment is large enough to sync while authentication runs.
	for i := range rows {
		rows[i].Value = make([]byte, 4096)
	}
	before := e.State()
	if n, err := e.AppendBatchWithOptions(rows, WriteOptions{Sync: true}); n != 0 || err == nil {
		t.Fatal("acknowledged failed sync", n, err)
	}
	if e.State() != before {
		t.Fatal("published before durable confirmation")
	}
	unblock.Do(func() { close(release) })
	e.Close() // deliberately returns the injected descriptor/sync error
	cfg.Index = nil
	recovered, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	assertAtomicHistory(t, recovered.Snapshot(), rows)
}

func assertAtomicHistory(t *testing.T, s *Snapshot, rows []model.Record) {
	t.Helper()
	lo, hi := model.Key{}, model.NewKey(1000000, 0)
	got, proof, err := s.ProveRange(lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	equalRows(t, got, rows)
	if err := (Verifier{}).VerifyRange(s.State().Root, s.State(), lo, hi, got, proof); err != nil {
		t.Fatal(err)
	}
}

// The subprocess bypasses Close and all Go defers. This tests actual process
// exit; separate truncation tests below model loss of un-synced disk suffixes.
func TestAtomicBatchCrashProcess(t *testing.T) {
	if directory := os.Getenv("VLSTORE_ATOMIC_CRASH_DIR"); directory != "" {
		cfg := DefaultConfig(directory)
		cfg.CreateIfMissing = true
		cfg.WriteBufferSize = testBufferSize(t, 96)
		if os.Getenv("VLSTORE_ATOMIC_COMPACT_TAIL") == "true" {
			cfg.BMBVersion = bmbtree.CompactTailVersion
		}
		e, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		count, err := strconv.Atoi(os.Getenv("VLSTORE_ATOMIC_COUNT"))
		if err != nil || count < 70 {
			t.Fatal("invalid child count")
		}
		rows := indexRows(count)
		if _, err := e.AppendBatch(rows[:70]); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("VLSTORE_ATOMIC_CHECKPOINT") == "true" {
			if _, err := e.Checkpoint(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.AppendBatchWithOptions(rows[70:], WriteOptions{Sync: os.Getenv("VLSTORE_ATOMIC_SYNC") == "true"}); err != nil {
			t.Fatal(err)
		}
		json.NewEncoder(os.Stdout).Encode(e.State())
		os.Exit(42)
	}
	for _, synced := range []bool{false, true} {
		t.Run(fmt.Sprint(synced), func(t *testing.T) {
			cfg, expected := crashBatchDatabase(t, synced)
			e, err := Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if e.State() != expected {
				t.Fatal("complete batch or its authenticated state was lost")
			}
			assertAtomicHistory(t, e.Snapshot(), indexRows(320))
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			e, err = Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			if e.State() != expected {
				t.Fatal("recovery was not repeatable")
			}
		})
	}
}

func crashBatchDatabase(t *testing.T, synced bool) (Config, State) {
	return crashBatchDatabaseAt(t, synced, 320, true)
}

func crashBatchDatabaseAt(t *testing.T, synced bool, count int, checkpoint bool) (Config, State) {
	t.Helper()
	return crashBatchDatabaseWithTail(t, synced, count, checkpoint, false)
}

func crashBatchDatabaseWithTail(t *testing.T, synced bool, count int, checkpoint, compactTail bool) (Config, State) {
	t.Helper()
	cfg := testConfig(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestAtomicBatchCrashProcess$")
	cmd.Env = append(os.Environ(), "VLSTORE_ATOMIC_CRASH_DIR="+cfg.Directory,
		fmt.Sprintf("VLSTORE_ATOMIC_SYNC=%t", synced), fmt.Sprintf("VLSTORE_ATOMIC_COUNT=%d", count),
		fmt.Sprintf("VLSTORE_ATOMIC_CHECKPOINT=%t", checkpoint), fmt.Sprintf("VLSTORE_ATOMIC_COMPACT_TAIL=%t", compactTail))
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Fatalf("child did not exit at the crash point: %v\n%s", err, output)
	}
	var state State
	if err := json.Unmarshal(output, &state); err != nil {
		t.Fatalf("child state: %v\n%s", err, output)
	}
	return cfg, state
}

func TestCompactTailCrashAndFrozenIndexRecovery(t *testing.T) {
	for _, torn := range []bool{false, true} {
		t.Run(fmt.Sprintf("torn=%t", torn), func(t *testing.T) {
			cfg, complete := crashBatchDatabaseWithTail(t, true, 320, true, true)
			want := complete
			if torn {
				saved, err := readManifest(cfg.Directory)
				if err != nil {
					t.Fatal(err)
				}
				want = saved.State
				path := componentPath(cfg.Directory, 4, ".vlog")
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Truncate(path, info.Size()-1); err != nil {
					t.Fatal(err)
				}
			}
			e, err := Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if e.State() != want || e.State().ActiveState.Version != bmbtree.CompactTailVersion {
				t.Fatal("lost committed compact state or recovered a torn batch")
			}
			assertAtomicHistory(t, e.Snapshot(), indexRows(int(want.TotalRecords)))
			if torn {
				if _, err := e.AppendBatchWithOptions(indexRows(320)[want.TotalRecords:], WriteOptions{Sync: true}); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			wrong := cfg
			wrong.BMBVersion = bmbtree.ProtocolVersion
			if reopened, err := Open(wrong); err == nil {
				reopened.Close()
				t.Fatal("opened a compact database with a padded format override")
			}
			if err := os.Remove(componentPath(cfg.Directory, 1, ".idx")); err != nil {
				t.Fatal(err)
			}
			cfg.ExpectedRoot = &complete.Root
			e, err = Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			if e.State() != complete || !e.Components()[0].OnDisk {
				t.Fatal("compact recovery did not rebuild the original frozen root")
			}
			assertAtomicHistory(t, e.Snapshot(), indexRows(320))
		})
	}
}

func TestRecoveryDiscardsAllFragmentsOfTornBatch(t *testing.T) {
	for _, cut := range []string{"missing-last", "empty-last", "partial-header", "partial-body", "missing-middle", "partial-middle"} {
		t.Run(cut, func(t *testing.T) {
			cfg, expected := crashBatchDatabase(t, false)
			saved, err := readManifest(cfg.Directory)
			if err != nil {
				t.Fatal(err)
			}
			path := componentPath(cfg.Directory, 4, ".vlog")
			switch cut {
			case "missing-last":
				err = os.Remove(path)
			case "empty-last":
				err = os.Truncate(path, disktable.ValueFileHeaderBytes)
			case "partial-header":
				err = os.Truncate(path, disktable.ValueFileHeaderBytes+7)
			case "partial-body":
				info, statErr := os.Stat(path)
				if statErr != nil {
					t.Fatal(statErr)
				}
				err = os.Truncate(path, info.Size()-1)
			case "missing-middle":
				err = os.Remove(componentPath(cfg.Directory, 2, ".vlog"))
			case "partial-middle":
				err = os.Truncate(componentPath(cfg.Directory, 2, ".vlog"), disktable.ValueFileHeaderBytes+disktable.FragmentHeaderBytes+3)
			}
			if err != nil {
				t.Fatal(err)
			}
			e, err := Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if e.State() != saved.State {
				t.Fatal("retained part of the torn batch")
			}
			assertAtomicHistory(t, e.Snapshot(), indexRows(70))
			if e.activeValues.Size() != saved.ActiveLogEnd {
				t.Fatal("did not remove the first fragment of the torn batch")
			}
			if _, err := os.Stat(componentPath(cfg.Directory, 2, ".vlog")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("kept a discarded suffix file", err)
			}
			if _, err := e.AppendBatchWithOptions(indexRows(320)[70:], WriteOptions{Sync: true}); err != nil {
				t.Fatal(err)
			}
			if e.State() != expected {
				t.Fatal("retry changed the logical root")
			}
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRecoveryRebuildsIndexesAndRejectsCorruptLogs(t *testing.T) {
	for _, mode := range []string{"missing-index", "bad-index", "bad-frame"} {
		t.Run(mode, func(t *testing.T) {
			cfg, expected := crashBatchDatabase(t, true)
			path := componentPath(cfg.Directory, 1, ".idx")
			switch mode {
			case "missing-index":
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			case "bad-index":
				if err := os.WriteFile(path, []byte("incomplete index"), 0600); err != nil {
					t.Fatal(err)
				}
			case "bad-frame":
				path = componentPath(cfg.Directory, 2, ".vlog")
				f, err := os.OpenFile(path, os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteAt([]byte{255}, disktable.ValueFileHeaderBytes+disktable.FragmentHeaderBytes+20)
				f.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			e, err := Open(cfg)
			if mode == "bad-frame" {
				if !errors.Is(err, disktable.ErrCorruptLog) {
					if e != nil {
						e.Close()
					}
					t.Fatal("silently discarded corrupted history", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			if e.State() != expected {
				t.Fatal("index repair changed history")
			}
			assertAtomicHistory(t, e.Snapshot(), indexRows(320))
		})
	}
}

func TestAtomicRootDoesNotDependOnBatching(t *testing.T) {
	rows := indexRows(320)
	var root model.Digest
	for _, batch := range []int{1, 31, 96, 250, 320} {
		e, err := Open(testConfig(t))
		if err != nil {
			t.Fatal(err)
		}
		for first := 0; first < len(rows); first += batch {
			if _, err := e.AppendBatch(rows[first:min(first+batch, len(rows))]); err != nil {
				t.Fatal(err)
			}
		}
		if batch == 1 {
			root = e.State().Root
		} else if root != e.State().Root {
			t.Fatal("physical batch framing changed the root")
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSyncAndNoSyncCannotBeCombined(t *testing.T) {
	cfg := testConfig(t)
	cfg.Flush.NoSync = true
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if n, err := e.AppendBatchWithOptions(indexRows(1), WriteOptions{Sync: true}); n != 0 || err == nil {
		t.Fatal(n, err)
	}
	if e.State().TotalRecords != 0 || e.appendErr != nil {
		t.Fatal("invalid options changed the writer")
	}
}

func TestRecoveryRebuildsSavedFrozenIndex(t *testing.T) {
	cfg := testConfig(t)
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rows := indexRows(114)
	e.AppendBatch(rows)
	expected := e.State()
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(cfg.Directory, "000001.idx")); err != nil {
		t.Fatal(err)
	}
	e, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if e.State() != expected || !e.Components()[0].OnDisk {
		t.Fatal("failed to rebuild saved frozen index")
	}
	assertAtomicHistory(t, e.Snapshot(), rows)
}

func TestSyncCoversEarlierAsyncBatchesAndExactComponentEnd(t *testing.T) {
	cfg, expected := crashBatchDatabaseAt(t, true, 288, false)
	// An empty next log has no logical data and can be reconstructed from K.
	if err := os.Remove(componentPath(cfg.Directory, 4, ".vlog")); err != nil {
		t.Fatal(err)
	}
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if e.State() != expected || e.State().ActiveState.RecordCount != 0 {
		t.Fatal("lost the earlier async prefix or the exact-K batch")
	}
	assertAtomicHistory(t, e.Snapshot(), indexRows(288))
	if _, err := e.AppendBatchWithOptions(indexRows(320)[288:], WriteOptions{Sync: true}); err != nil {
		t.Fatal("could not continue after exact-K recovery", err)
	}
}

func TestLegacyValueLogsRemainReadOnly(t *testing.T) {
	cfg := testConfig(t)
	values, err := disktable.CreateValueFile(componentPath(cfg.Directory, 1, ".vlog"))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := bmbtree.New(1, 0, bmbtree.Config{Algorithm: cfg.Algorithm, MaxRecords: 96, ValueHashWorkers: 1}, values)
	if err != nil {
		t.Fatal(err)
	}
	rows := indexRows(70)
	if err := tree.AppendBatch(rows); err != nil {
		t.Fatal(err)
	}
	i, _, err := newIndex(nil, cfg.Algorithm)
	if err != nil {
		t.Fatal(err)
	}
	state := checkpointState(tree.State(), i.Snapshot())
	data, err := json.Marshal(datasetManifest{Version: 1, State: state, ActiveLogEnd: values.Size()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Directory, datasetManifestName), data, 0600); err != nil {
		t.Fatal(err)
	}
	values.Close()
	reader, err := Open(readOnlyConfig(cfg, &state.Root))
	if err != nil {
		t.Fatal(err)
	}
	assertAtomicHistory(t, reader.Snapshot(), rows)
	reader.Close()
	// Physical frame metadata must not alter any logical authenticated state.
	fresh, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.AppendBatch(rows); err != nil {
		t.Fatal(err)
	}
	if fresh.State() != state {
		t.Fatal("legacy and framed logs produced different authenticated states")
	}
	fresh.Close()
	if writer, err := Open(cfg); !errors.Is(err, ErrLegacyReadOnly) {
		if writer != nil {
			writer.Close()
		}
		t.Fatal("silently appended a new protocol to legacy data", err)
	}
}
