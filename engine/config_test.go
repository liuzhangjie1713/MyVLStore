package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"VLStore/disktable"
	"VLStore/memtable/bmbtree"
)

func TestResourceDefaultsAndDerivedCapacity(t *testing.T) {
	cfg := DefaultConfig(t.TempDir())
	if cfg.WriteBufferSize != 64<<20 || cfg.ReadCacheSize != 64<<20 || cfg.FlushQueueDepth != 2 || cfg.Flush.NoSync {
		t.Fatal("unexpected defaults", cfg)
	}
	cfg.CreateIfMissing = true
	e, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s := e.Stats()
	if e.State().MaxCompRecords != s.ComponentMemory.MaxRecords || s.ComponentMemory.Size() > cfg.WriteBufferSize || s.ComponentMemory.MaxRecords >= bmbtree.MaxRecords {
		t.Fatal("write buffer budget did not determine K", s)
	}
	if s.ReadCacheSize != cfg.ReadCacheSize || s.WriteBufferSize != cfg.WriteBufferSize || s.FlushQueueDepth != cfg.FlushQueueDepth {
		t.Fatal("resource configuration unavailable in stats", s)
	}
}

func TestInvalidResourceConfiguration(t *testing.T) {
	for name, mutate := range map[string]func(*Config){
		"write-buffer": func(c *Config) { c.WriteBufferSize = 1 },
		"queue":        func(c *Config) { c.FlushQueueDepth = 0 },
		"read-cache":   func(c *Config) { c.ReadCacheSize = ^uint64(0) },
		"cache-bypass": func(c *Config) { c.Flush.ReadOptions.Cache = disktable.NewPageCache(1) },
		"hash-workers": func(c *Config) { c.ValueHashWorkers = 0 },
		"write-flags":  func(c *Config) { c.WriteOptimizations = 128 },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t)
			mutate(&cfg)
			if e, err := Open(cfg); err == nil {
				e.Close()
				t.Fatal("accepted invalid configuration")
			}
		})
	}
}

func TestSharedReadBudgetAcrossFlushAndReopen(t *testing.T) {
	for _, budget := range []uint64{0, bmbtree.PageBytes - 1, 2 * bmbtree.PageBytes} {
		cfg := testConfig(t)
		cfg.WriteBufferSize = testBufferSize(t, 1056)
		cfg.ReadCacheSize = budget
		cfg.Flush.NoSync = true
		cfg.Flush.ReadOptions.InternalCache = disktable.CacheAll
		e, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		rows := indexRows(1056*3 + 17)
		if _, err := e.AppendBatch(rows); err != nil {
			t.Fatal(err)
		}
		saved, err := e.Checkpoint(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		lo, hi := rows[0].Key, rows[len(rows)-1].Key
		got, proof, err := e.Snapshot().ProveRange(lo, hi)
		if err != nil {
			t.Fatal(err)
		}
		if err := (Verifier{}).VerifyRange(saved.Root, saved, lo, hi, got, proof); err != nil {
			t.Fatal(err)
		}
		if used := e.Stats().ReadCacheUsed; used > budget || budget >= bmbtree.PageBytes && used == 0 {
			t.Fatal("Flush did not respect the shared read cache budget", budget, used)
		}
		data, err := os.ReadFile(filepath.Join(cfg.Directory, datasetManifestName))
		if err != nil {
			t.Fatal(err)
		}
		var manifest datasetManifest
		if err := json.Unmarshal(data, &manifest); err != nil {
			t.Fatal(err)
		}
		if manifest.WriteBufferSize != cfg.WriteBufferSize || manifest.State.MaxCompRecords != 1056 {
			t.Fatal("build budget and effective K were not saved", manifest)
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		if e.Stats().ReadCacheUsed != 0 {
			t.Fatal("closed engine retained cache reservations")
		}
		// Reopening changes the read budget, never the saved component capacity.
		opts := readOnlyConfig(cfg, &saved.Root)
		opts.ReadCacheSize = bmbtree.PageBytes
		opts.Flush.ReadOptions.InternalCache = disktable.CacheAll
		d, err := Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		got, proof, err = d.Snapshot().ProveRange(lo, hi)
		if err != nil {
			d.Close()
			t.Fatal(err)
		}
		if d.State() != saved || d.Stats().ReadCacheUsed > opts.ReadCacheSize {
			d.Close()
			t.Fatal("reopening changed K or exceeded the read budget")
		}
		if err := (Verifier{}).VerifyRange(saved.Root, saved, lo, hi, got, proof); err != nil {
			d.Close()
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if d.Stats().ReadCacheUsed != 0 {
			t.Fatal("closed dataset retained cache reservations")
		}
	}
}
