package disktable_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"VLStore/disktable"
	"VLStore/internal/testutil"
	"VLStore/memtable"
	bmb "VLStore/memtable/bmbtree"
	"VLStore/model"
)

func diskFixture(t testing.TB, n, valueBytes int, algorithm model.Algorithm) (*bmb.View, bmb.State, *disktable.ValueFile, string, []model.Record) {
	t.Helper()
	dir := t.TempDir()
	values, err := disktable.CreateValueFile(filepath.Join(dir, "000001.vlog"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { values.Close() })
	cfg := memtable.DefaultConfig()
	cfg.Algorithm, cfg.MaxRecords = algorithm, uint64(n)
	tree, err := bmb.New(7, 100, cfg, values)
	if err != nil {
		t.Fatal(err)
	}
	rows := testutil.OrderedRecords(n, valueBytes)
	oldN := 70
	if oldN >= n {
		oldN = n - 1
	}
	if err := tree.AppendBatch(rows[:oldN]); err != nil {
		t.Fatal(err)
	}
	old := tree.State()
	if err := tree.AppendBatch(rows[oldN:]); err != nil {
		t.Fatal(err)
	}
	return tree.AcquireView(), old, values, filepath.Join(dir, "000001.idx"), rows
}
func TestMemoryDiskProofIdentity(t *testing.T) {
	for _, a := range []model.Algorithm{model.SHA256, model.BLAKE3} {
		for _, n := range []int{32, 96, 1056, 32800} {
			t.Run(fmt.Sprintf("hash%d/n%d", a, n), func(t *testing.T) {
				memory, old, values, path, rows := diskFixture(t, n, 19, a)
				flushed, err := disktable.FlushBMB(context.Background(), path, memory, values, disktable.FlushOptions{})
				if err != nil {
					t.Fatal(err)
				}
				flushed.Close()
				var exported bytes.Buffer
				if _, err := memory.WriteIndexTo(&exported); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(data, exported.Bytes()) {
					t.Fatal("flush changed physical index bytes", err)
				}
				for _, policy := range []disktable.InternalCache{disktable.CacheTop, disktable.CacheAll, disktable.CacheNone} {
					root := memory.State().Root
					table, err := disktable.OpenBMB(path, values, disktable.BMBOptions{InternalCache: policy, Cache: disktable.NewPageCache(2), ExpectedRoot: &root})
					if err != nil {
						t.Fatal(err)
					}
					if table.State() != memory.State() {
						t.Fatal("checkpoint changed")
					}
					queries := [][2]model.Key{{model.KeyFromUint64(0), model.KeyFromUint64(uint64(n)*2 + 9)}, {rows[0].Key, rows[0].Key}, {model.KeyFromUint64(1), model.KeyFromUint64(1)}, {rows[n/3].Key, rows[n-2].Key}, {rows[n-1].Key, model.KeyFromUint64(uint64(n)*2 + 9)}, {model.KeyFromUint64(uint64(n)*2 + 1), model.KeyFromUint64(uint64(n)*2 + 9)}}
					for _, query := range queries {
						want, wp, err := memory.ProveRange(query[0], query[1])
						if err != nil {
							t.Fatal(err)
						}
						got, gp, err := table.ProveRange(query[0], query[1])
						if err != nil {
							t.Fatal(err)
						}
						if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gp, wp) {
							t.Fatal("memory/disk range or proof differs")
						}
						if err := bmb.VerifyRange(root, table.State(), query[0], query[1], got, gp); err != nil {
							t.Fatal(err)
						}
					}
					before := values.IOStats()
					want, err := memory.ProveConsistency(old)
					if err != nil {
						t.Fatal(err)
					}
					got, err := table.ProveConsistency(old)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(want, got) {
						t.Fatal("consistency differs")
					}
					if values.IOStats() != before {
						t.Fatal("consistency read values")
					}
					if err := bmb.VerifyConsistency(old.Root, old, root, table.State(), got); err != nil {
						t.Fatal(err)
					}
					verifier := bmb.Verifier{}
					view := table.Snapshot()
					row, found, p, err := view.ProveGet(rows[n/2].Key)
					if err != nil || !found {
						t.Fatal(err)
					}
					if err := verifier.VerifyGet(root, view.Checkpoint(), row.Key, row, found, p); err != nil {
						t.Fatal(err)
					}
					if _, _, err := table.ProveRange(rows[1].Key, rows[0].Key); !errors.Is(err, memtable.ErrInvalidRange) {
						t.Fatal(err)
					}
					table.Close()
				}
				reopened, err := disktable.OpenReadOnlyValueFile(valuesPath(path))
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				table, err := disktable.OpenBMB(path, reopened, disktable.BMBOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer table.Close()
				row, ok, err := table.Get(rows[n-1].Key)
				if err != nil || !ok || !bytes.Equal(row.Value, rows[n-1].Value) {
					t.Fatal("reopened query", err)
				}
			})
		}
	}
}
func valuesPath(index string) string { return index[:len(index)-4] + ".vlog" }

func TestRangeCoalescesIndexAndValues(t *testing.T) {
	memory, _, values, path, rows := diskFixture(t, 16384, 1024, model.SHA256)
	table, err := disktable.FlushBMB(context.Background(), path, memory, values, disktable.FlushOptions{ReadOptions: disktable.BMBOptions{InternalCache: disktable.CacheAll}})
	if err != nil {
		t.Fatal(err)
	}
	defer table.Close()
	beforeIndex, beforeValues := table.IOStats(), values.IOStats()
	got, p, err := table.ProveRange(rows[17].Key, rows[10016].Key)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10000 || !bytes.Equal(got[500].Value, rows[517].Value) {
		t.Fatal("range rows")
	}
	if err := bmb.VerifyRange(table.State().Root, table.State(), rows[17].Key, rows[10016].Key, got, p); err != nil {
		t.Fatal(err)
	}
	indexCalls, valueCalls := table.IOStats().ReadCalls-beforeIndex.ReadCalls, values.IOStats().ReadCalls-beforeValues.ReadCalls
	if indexCalls > 8 || valueCalls != 10 {
		t.Fatalf("reads index=%d values=%d", indexCalls, valueCalls)
	}
	t.Logf("10000 rows: index ReadAt=%d, value ReadAt=%d", indexCalls, valueCalls)
	single, err := disktable.OpenBMB(path, values, disktable.BMBOptions{PerRecordValues: true})
	if err != nil {
		t.Fatal(err)
	}
	defer single.Close()
	before := values.IOStats()
	plain, sp, err := single.ProveRange(rows[17].Key, rows[10016].Key)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, plain) || !reflect.DeepEqual(p, sp) {
		t.Fatal("batching changed result/proof")
	}
	if values.IOStats().ReadCalls-before.ReadCalls != 10000 {
		t.Fatal("per-record experiment path not used")
	}
}

func TestDiskCorruptionAndReadErrors(t *testing.T) {
	memory, _, values, path, rows := diskFixture(t, 1056, 13, model.SHA256)
	table, err := disktable.FlushBMB(context.Background(), path, memory, values, disktable.FlushOptions{})
	if err != nil {
		t.Fatal(err)
	}
	table.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	footer := len(data) - bmb.PageBytes
	for _, offset := range []int{footer, footer + 8, footer + 9, footer + 10, footer + 32, footer + 184, footer + 192, footer + 224, footer + 300} {
		changed := append([]byte(nil), data...)
		changed[offset] ^= 1
		badPath := filepath.Join(t.TempDir(), "bad.idx")
		if err := os.WriteFile(badPath, changed, 0600); err != nil {
			t.Fatal(err)
		}
		if opened, err := disktable.OpenBMB(badPath, values, disktable.BMBOptions{}); err == nil {
			opened.Close()
			t.Fatalf("accepted footer corruption at %d", offset-footer)
		}
	}
	for _, size := range []int{0, 4095, len(data) - 1, len(data) + bmb.PageBytes} {
		bad := make([]byte, size)
		copy(bad, data)
		p := filepath.Join(t.TempDir(), "size.idx")
		os.WriteFile(p, bad, 0600)
		if opened, err := disktable.OpenBMB(p, values, disktable.BMBOptions{}); err == nil {
			opened.Close()
			t.Fatal("accepted truncated/extended index")
		}
	}
	wrong := memory.State().Root
	wrong[0] ^= 1
	if opened, err := disktable.OpenBMB(path, values, disktable.BMBOptions{ExpectedRoot: &wrong}); err == nil {
		opened.Close()
		t.Fatal("accepted wrong anchor")
	}
	changed := append([]byte(nil), data...)
	binary.BigEndian.PutUint16(changed[2:4], 65535)
	badPath := filepath.Join(t.TempDir(), "leaf.idx")
	os.WriteFile(badPath, changed, 0600)
	opened, err := disktable.OpenBMB(badPath, values, disktable.BMBOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := opened.ProveGet(rows[0].Key); err == nil {
		t.Fatal("corrupt page count did not return error")
	}
	opened.Close()
	opened, err = disktable.OpenBMB(path, values, disktable.BMBOptions{})
	if err != nil {
		t.Fatal(err)
	}
	opened.Close()
	if _, _, _, err := opened.ProveGet(rows[0].Key); !errors.Is(err, os.ErrClosed) {
		t.Fatal("read error lost", err)
	}
	// The root authenticates logical data, not raw file offsets. Altered bodies
	// must be rejected by the existing independently anchored verifier.
	f, err := os.OpenFile(valuesPath(path), os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteAt([]byte{255}, disktable.ValueFileHeaderBytes+model.RecordHeaderBytes)
	f.Close()
	opened, err = disktable.OpenBMB(path, values, disktable.BMBOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	row, found, proof, err := opened.ProveGet(rows[0].Key)
	if err != nil {
		t.Fatal(err)
	}
	if bmb.VerifyGet(memory.State().Root, opened.State(), row.Key, row, found, proof) == nil {
		t.Fatal("accepted corrupt body")
	}
}
func TestFlushFailuresPreserveView(t *testing.T) {
	memory, _, values, path, rows := diskFixture(t, 96, 17, model.SHA256)
	state := memory.State()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := disktable.FlushBMB(ctx, path, memory, values, disktable.FlushOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancelled flush published file")
	}
	os.WriteFile(path, []byte("existing"), 0600)
	if _, err := disktable.FlushBMB(context.Background(), path, memory, values, disktable.FlushOptions{}); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	existing, _ := os.ReadFile(path)
	if string(existing) != "existing" {
		t.Fatal("overwrote index")
	}
	if memory.State() != state {
		t.Fatal("flush changed memory checkpoint")
	}
	if row, ok, err := memory.Get(rows[30].Key); err != nil || !ok || !bytes.Equal(row.Value, rows[30].Value) {
		t.Fatal("failed flush lost query", err)
	}
	matches, _ := filepath.Glob(path + ".tmp-*")
	if len(matches) != 0 {
		t.Fatal("left temporary files")
	}
}

func TestSharedInternalCacheBudgetAndClose(t *testing.T) {
	memory, _, values, path, rows := diskFixture(t, 1056, 17, model.SHA256)
	flushed, err := disktable.FlushBMB(context.Background(), path, memory, values, disktable.FlushOptions{})
	if err != nil {
		t.Fatal(err)
	}
	flushed.Close()
	cache := disktable.NewPageCache(2)
	opts := disktable.BMBOptions{InternalCache: disktable.CacheNone, Cache: cache}
	first, err := disktable.OpenBMB(path, values, opts)
	if err != nil {
		t.Fatal(err)
	}
	second, err := disktable.OpenBMB(path, values, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []*disktable.BMBTable{first, second} {
		for _, i := range []int{0, 1024, 200} {
			if _, ok, err := table.Get(rows[i].Key); err != nil || !ok {
				t.Fatal(err)
			}
			if cache.Bytes() > 2*bmb.PageBytes {
				t.Fatal("cache exceeded shared budget")
			}
		}
	}
	if cache.Bytes() == 0 {
		t.Fatal("cache unused")
	}
	first.Close()
	second.Close()
	if cache.Bytes() != 0 {
		t.Fatal("closed source retained in cache")
	}
}

func TestSharedPinnedAndLRUBudget(t *testing.T) {
	memory, _, values, path, rows := diskFixture(t, 1056, 17, model.SHA256)
	flushed, err := disktable.FlushBMB(context.Background(), path, memory, values, disktable.FlushOptions{})
	if err != nil {
		t.Fatal(err)
	}
	flushed.Close()
	cache := disktable.NewPageCache(2)
	opts := disktable.BMBOptions{InternalCache: disktable.CacheAll, Cache: cache}
	first, err := disktable.OpenBMB(path, values, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := disktable.OpenBMB(path, values, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if first.IOStats().PinnedBytes != bmb.PageBytes || second.IOStats().PinnedBytes != bmb.PageBytes || cache.Bytes() != 2*bmb.PageBytes {
		t.Fatal("pinned pages bypassed the shared budget", first.IOStats(), second.IOStats(), cache.Bytes())
	}
	first.Close()
	if cache.Bytes() != bmb.PageBytes {
		t.Fatal("closing did not release the pinned reservation", cache.Bytes())
	}
	if _, ok, err := second.Get(rows[1024].Key); err != nil || !ok {
		t.Fatal(err)
	}
	if cache.Bytes() != 2*bmb.PageBytes {
		t.Fatal("released pinned space was not reusable by LRU", cache.Bytes())
	}
	second.Close()
	if cache.Bytes() != 0 {
		t.Fatal("closed tables retained cache space")
	}
}
