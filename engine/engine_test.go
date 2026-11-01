package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"VLStore/disktable"
	"VLStore/internal/testutil"
	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

func testConfig(t testing.TB) Config {
	cfg := DefaultConfig(t.TempDir())
	cfg.CreateIfMissing = true
	cfg.WriteBufferSize = testBufferSize(t, 96)
	return cfg
}

func readOnlyConfig(cfg Config, root *model.Digest) Config {
	cfg.ReadOnly = true
	cfg.CreateIfMissing, cfg.ErrorIfExists = false, false
	cfg.ExpectedRoot = root
	return cfg
}

func testBufferSize(t testing.TB, records uint64) uint64 {
	t.Helper()
	layout, err := bmbtree.MemoryLayoutForRecords(records)
	if err != nil {
		t.Fatal(err)
	}
	return layout.Size()
}
func TestRolloverSnapshotsAndDiskPublication(t *testing.T) {
	for _, a := range []model.Algorithm{model.SHA256, model.BLAKE3} {
		t.Run(fmt.Sprint(a), func(t *testing.T) {
			cfg := testConfig(t)
			cfg.Algorithm = a
			e, err := Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			rows := testutil.OrderedRecords(320, 27)
			if n, err := e.AppendBatch(rows[:70]); err != nil || n != 70 {
				t.Fatal(n, err)
			}
			old := e.Components()[0].View
			oldCP := old.Checkpoint()
			oldRows, oldProof, err := old.ProveRange(rows[20].Key, rows[69].Key)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := e.AppendBatch(rows[70:]); err != nil || n != 250 {
				t.Fatal(n, err)
			}
			if err := e.WaitFlush(context.Background()); err != nil {
				t.Fatal(err)
			}
			list := e.Components()
			if len(list) != 4 {
				t.Fatal("component count", len(list))
			}
			var all []model.Record
			for i, c := range list {
				if c.ID != uint64(i+1) || c.StartSeq != uint64(i*96) || c.OnDisk != (i < 3) {
					t.Fatal("component state", i, c.ID, c.StartSeq, c.OnDisk)
				}
				got, proof, err := c.View.ProveRange(rows[0].Key, rows[len(rows)-1].Key)
				if err != nil {
					t.Fatal(err)
				}
				cp := c.View.Checkpoint()
				if err := (bmbtree.Verifier{}).VerifyRange(cp.RootDigest(), cp, rows[0].Key, rows[len(rows)-1].Key, got, proof); err != nil {
					t.Fatal(err)
				}
				all = append(all, got...)
			}
			if !reflect.DeepEqual(all, rows) {
				t.Fatal("rollover lost/reordered records")
			}
			if old.Count() != 70 || old.Checkpoint().RootDigest() != oldCP.RootDigest() {
				t.Fatal("old snapshot changed")
			}
			again, p, err := old.ProveRange(rows[20].Key, rows[69].Key)
			if err != nil || !reflect.DeepEqual(again, oldRows) || !reflect.DeepEqual(p, oldProof) {
				t.Fatal("old view not usable after flush", err)
			}
			cp, err := list[0].View.ProveConsistency(oldCP)
			if err != nil {
				t.Fatal(err)
			}
			next := list[0].View.Checkpoint()
			if err := (bmbtree.Verifier{}).VerifyConsistency(oldCP.RootDigest(), oldCP, next.RootDigest(), next, cp); err != nil {
				t.Fatal(err)
			}
			if n, err := e.AppendBatch([]model.Record{rows[0]}); n != 0 || !errors.Is(err, memtable.ErrOrder) {
				t.Fatal("global order", n, err)
			}
			if stats := e.Stats(); stats.Flushes != 3 || stats.DiskComponents != 3 || stats.FrozenMemoryComponents != 0 {
				t.Fatal(stats)
			}
		})
	}
}
func TestForegroundContinuesAndQueueBackpressure(t *testing.T) {
	cfg := testConfig(t)
	cfg.FlushQueueDepth = 1
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer func() { unblock.Do(func() { close(release) }); e.Close() }()
	realFlush := e.flush
	var first sync.Once
	e.flush = func(ctx context.Context, path string, v *bmbtree.View, values *disktable.ValueFile, opts disktable.FlushOptions) (*disktable.BMBTable, error) {
		first.Do(func() { close(entered); <-release })
		return realFlush(ctx, path, v, values, opts)
	}
	rows := testutil.OrderedRecords(288, 17)
	if _, err := e.AppendBatch(rows[:96]); err != nil {
		t.Fatal(err)
	}
	<-entered
	if n, err := e.AppendBatch(rows[96:192]); err != nil || n != 96 {
		t.Fatal("blocked without full queue", n, err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.AppendBatch(rows[192:]); done <- err }()

	// Backpressure keeps the previous global checkpoint visible. A full active
	// component is never published without its MMR leaf and next empty tail.
	deadline := time.Now().Add(3 * time.Second)
	for e.mu.TryLock() {
		e.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("producer did not start")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatal("queue did not apply backpressure", err)
	case <-time.After(20 * time.Millisecond):
	}
	if s := e.Snapshot(); s.Count() != 192 || s.state.ActiveState.RecordCount != 0 || s.state.FrozenCount() != 2 {
		t.Fatal("inconsistent snapshot during backpressure", s.State())
	}

	captured := e.Components()[0].View
	if _, ok, err := captured.Get(rows[20].Key); err != nil || !ok {
		t.Fatal("reader blocked by flush", err)
	}
	unblock.Do(func() { close(release) })
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("writer did not resume")
	}
	if err := e.WaitFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := captured.Get(rows[20].Key); err != nil || !ok {
		t.Fatal("retained memory snapshot broken", err)
	}
}
func TestFlushFailureRetainsMemoryAndStopsWrites(t *testing.T) {
	cfg := testConfig(t)
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("injected disk failure")
	e.flush = func(context.Context, string, *bmbtree.View, *disktable.ValueFile, disktable.FlushOptions) (*disktable.BMBTable, error) {
		return nil, sentinel
	}
	rows := testutil.OrderedRecords(97, 19)
	if n, err := e.AppendBatch(rows[:96]); n != 96 || err != nil {
		t.Fatal(n, err)
	}
	if err := e.WaitFlush(context.Background()); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	list := e.Components()
	if list[0].OnDisk || !list[0].View.Frozen() {
		t.Fatal("failed flush replaced memory")
	}
	if _, ok, err := list[0].View.Get(rows[40].Key); err != nil || !ok {
		t.Fatal(err)
	}
	if n, err := e.AppendBatch(rows[96:]); n != 0 || !errors.Is(err, sentinel) {
		t.Fatal("writes continued after disk failure", n, err)
	}
	if err := e.Close(); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if err := e.Close(); !errors.Is(err, sentinel) {
		t.Fatal("close not idempotent")
	}
	if _, err := e.AppendBatch(rows[96:]); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}
func TestWaitCancellationAndFreshDirectory(t *testing.T) {
	cfg := testConfig(t)
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.WaitFlush(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.ErrorIfExists = true
	if _, err := Open(cfg); !errors.Is(err, os.ErrExist) {
		t.Fatal("ErrorIfExists did not reject the database", err)
	}
	cfg.Directory = filepath.Join(t.TempDir(), "new")
	cfg.WriteBufferSize = testBufferSize(t, 32) - 1
	if _, err := Open(cfg); err == nil {
		t.Fatal("accepted undersized write buffer")
	}
}
