package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"reflect"
	"time"

	"VLStore/engine"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

func main() {
	directory := flag.String("dir", "", "fresh component directory; default creates a temporary directory")
	count := flag.Int("records", 10000, "number of records")
	writeBufferSize := flag.Uint64("write-buffer-size", engine.DefaultWriteBufferSize, "single-component index budget in bytes, including reserves")
	flushQueueDepth := flag.Int("flush-queue-depth", engine.DefaultFlushQueueDepth, "number of waiting Flush jobs")
	readCacheSize := flag.Uint64("read-cache-size", engine.DefaultReadCacheSize, "shared pinned and LRU page budget in bytes; 0 disables caching")
	batch := flag.Int("batch", 70, "foreground batch size")
	algorithm := flag.String("hash", "sha256", "sha256 or blake3")
	noSync := flag.Bool("no-sync", false, "skip persistence synchronization for experiments")
	flag.Parse()
	if *count < 1 || *batch < 1 {
		log.Fatal("records and batch must be positive")
	}
	if *directory == "" {
		path, err := os.MkdirTemp("", "vlstore-flush-demo-*")
		if err != nil {
			log.Fatal(err)
		}
		*directory = path
	}
	cfg := engine.DefaultConfig(*directory)
	cfg.CreateIfMissing, cfg.ErrorIfExists = true, true
	cfg.WriteBufferSize, cfg.FlushQueueDepth, cfg.ReadCacheSize = *writeBufferSize, *flushQueueDepth, *readCacheSize
	cfg.Flush.NoSync = *noSync
	switch *algorithm {
	case "sha256":
	case "blake3":
		cfg.Algorithm = model.BLAKE3
	default:
		log.Fatal("unknown hash")
	}
	store, err := engine.Open(cfg)
	if err != nil {
		log.Fatal(err)
	}
	stats := store.Stats()
	fmt.Printf("write_buffer_size=%d max_records=%d arena_size=%d reserve_size=%d flush_queue_depth=%d read_cache_size=%d\n", stats.WriteBufferSize, stats.ComponentMemory.MaxRecords, stats.ComponentMemory.ArenaSize, stats.ComponentMemory.ReserveSize, stats.FlushQueueDepth, stats.ReadCacheSize)
	// Return errors through run, so Close also runs if verification fails.
	err = run(store, *count, *batch)
	closeErr := store.Close()
	if err != nil {
		log.Fatal(err)
	}
	if closeErr != nil {
		log.Fatal(closeErr)
	}
	fmt.Printf("directory=%s\n", *directory)
}
func run(store *engine.Engine, n, batch int) error {
	rows := make([]model.Record, n)
	for i := range rows {
		rows[i] = model.Record{Key: model.KeyFromUint64(uint64(i) * 2), Value: []byte(fmt.Sprintf("log-%d", i))}
	}
	old := store.State()
	captured := false
	started := time.Now()
	for pos := 0; pos < n; {
		end := pos + batch
		if end > n {
			end = n
		}
		written, err := store.AppendBatch(rows[pos:end])
		if err != nil {
			return fmt.Errorf("accepted %d of batch: %w", written, err)
		}
		pos = end
		if !captured && pos >= n/2 {
			old = store.State()
			captured = true
		}
	}
	fmt.Printf("records=%d append=%s\n", n, time.Since(started))
	// The in-process trusted writer supplies anchors for this demo. A remote
	// client must obtain them independently of an unverified server response.
	globalBefore := store.Snapshot()
	lo := n - 120
	if lo < 0 {
		lo = 0
	}
	wanted, rangeBefore, err := globalBefore.ProveRange(rows[lo].Key, rows[n-1].Key)
	if err != nil {
		return err
	}
	consistencyBefore, err := globalBefore.ProveConsistency(old)
	if err != nil {
		return err
	}
	before := store.Components()
	if err := store.WaitFlush(context.Background()); err != nil {
		return err
	}
	globalAfter := store.Snapshot()
	globalState := globalAfter.State()
	got, rangeAfter, err := globalAfter.ProveRange(rows[lo].Key, rows[n-1].Key)
	if err != nil {
		return err
	}
	consistencyAfter, err := globalAfter.ProveConsistency(old)
	if err != nil {
		return err
	}
	if globalBefore.State() != globalState || !reflect.DeepEqual(wanted, got) || !reflect.DeepEqual(rangeBefore, rangeAfter) || !reflect.DeepEqual(consistencyBefore, consistencyAfter) {
		return fmt.Errorf("global checkpoint/proof changed after Flush")
	}
	globalVerifier := engine.Verifier{}
	if err := globalVerifier.VerifyRange(globalState.Root, globalState, rows[lo].Key, rows[n-1].Key, got, rangeAfter); err != nil {
		return err
	}
	if err := globalVerifier.VerifyConsistency(old.Root, old, globalState.Root, globalState, consistencyAfter); err != nil {
		return err
	}
	fmt.Printf("engine_root=%x frozen=%d active=%d flush_unchanged=true\n", globalState.Root, globalState.FrozenCount(), globalState.ActiveState.RecordCount)
	fmt.Printf("global_range rows=%d verified=true witness_payload=%dB\n", len(got), rangeAfter.PayloadBytes())
	fmt.Printf("global_consistency %d->%d verified=true witness_payload=%dB\n", old.TotalRecords, globalState.TotalRecords, consistencyAfter.PayloadBytes())
	after := store.Components()
	verifier := bmbtree.Verifier{}
	for i, c := range after {
		if c.View.Count() == 0 {
			continue
		}
		cp := c.View.Checkpoint()
		if before[i].View.Checkpoint().RootDigest() != cp.RootDigest() {
			return fmt.Errorf("component %d root changed", c.ID)
		}
		lo, hi, _ := cp.Bounds()
		want, wp, err := before[i].View.ProveRange(lo, hi)
		if err != nil {
			return err
		}
		got, gp, err := c.View.ProveRange(lo, hi)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gp, wp) {
			return fmt.Errorf("component %d result/proof changed", c.ID)
		}
		if err := verifier.VerifyRange(cp.RootDigest(), cp, lo, hi, got, gp); err != nil {
			return err
		}
		fmt.Printf("component=%d start=%d count=%d disk=%t root=%x proof=%dB verified=true\n", c.ID, c.StartSeq, c.View.Count(), c.OnDisk, cp.RootDigest(), gp.PayloadBytes())
	}
	fmt.Printf("pipeline=%+v\n", store.Stats())
	return nil
}
