// datasetdemo separates dataset construction from queries in a later process.
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"

	"VLStore/engine"
	"VLStore/model"
)

func main() {
	mode := flag.String("mode", "build", "build, append or read")
	dir := flag.String("dir", "", "dataset directory (fresh for build)")
	n := flag.Int("records", 320, "records to generate")
	writeBufferSize := flag.Uint64("write-buffer-size", engine.DefaultWriteBufferSize, "single-component index budget in bytes, including reserves")
	flushQueueDepth := flag.Int("flush-queue-depth", engine.DefaultFlushQueueDepth, "number of waiting Flush jobs")
	readCacheSize := flag.Uint64("read-cache-size", engine.DefaultReadCacheSize, "shared pinned and LRU page budget in bytes; 0 disables caching")
	batch := flag.Int("batch", 70, "write batch size")
	algorithm := flag.String("hash", "sha256", "sha256 or blake3")
	rootHex := flag.String("root", "", "independently retained checkpoint root; optional for local self-check")
	lo := flag.Uint64("lo", 0, "inclusive numeric query key")
	hi := flag.Uint64("hi", 1000, "inclusive numeric query key")
	flag.Parse()
	if *dir == "" {
		log.Fatal("-dir is required")
	}
	cfg := engine.DefaultConfig(*dir)
	cfg.WriteBufferSize, cfg.FlushQueueDepth, cfg.ReadCacheSize = *writeBufferSize, *flushQueueDepth, *readCacheSize
	var err error
	switch *mode {
	case "build", "append":
		cfg.CreateIfMissing, cfg.ErrorIfExists = *mode == "build", *mode == "build"
		err = build(cfg, *n, *batch, *algorithm)
	case "read":
		cfg.ReadOnly, cfg.Algorithm = true, 0
		err = read(cfg, *rootHex, model.KeyFromUint64(*lo), model.KeyFromUint64(*hi))
	default:
		err = errors.New("mode must be build, append or read")
	}
	if err != nil {
		log.Fatal(err)
	}
}
func build(cfg engine.Config, n, batch int, algorithm string) error {
	if n < 0 || batch < 1 {
		return errors.New("records must be nonnegative and batch positive")
	}
	switch algorithm {
	case "sha256":
	case "blake3":
		cfg.Algorithm = model.BLAKE3
	default:
		return errors.New("unknown hash")
	}
	e, err := engine.Open(cfg)
	if err != nil {
		return err
	}
	defer e.Close()
	stats := e.Stats()
	fmt.Printf("write_buffer_size=%d max_records=%d arena_size=%d reserve_size=%d flush_queue_depth=%d read_cache_size=%d\n", stats.WriteBufferSize, stats.ComponentMemory.MaxRecords, stats.ComponentMemory.ArenaSize, stats.ComponentMemory.ReserveSize, stats.FlushQueueDepth, stats.ReadCacheSize)
	start := e.State().TotalRecords
	for first := 0; first < n; {
		end := min(n, first+batch)
		rows := make([]model.Record, end-first)
		for i := range rows {
			index := start + uint64(first+i)
			rows[i] = model.Record{Key: model.KeyFromUint64(index * 2), Value: []byte(fmt.Sprintf("log-%d", index))}
		}
		if _, err := e.AppendBatch(rows); err != nil {
			return err
		}
		first = end
	}
	saved, err := e.Checkpoint(context.Background())
	if err != nil {
		return err
	}
	if err := e.Close(); err != nil {
		return err
	}
	fmt.Printf("saved records=%d frozen=%d active=%d root=%x\n", saved.TotalRecords, saved.FrozenCount(), saved.ActiveState.RecordCount, saved.Root)
	return nil
}
func read(opts engine.Config, rootHex string, lo, hi model.Key) error {
	if rootHex != "" {
		data, err := hex.DecodeString(rootHex)
		if err != nil || len(data) != 32 {
			return errors.New("root must be 64 hexadecimal characters")
		}
		var root model.Digest
		copy(root[:], data)
		opts.ExpectedRoot = &root
	}
	d, err := engine.Open(opts)
	if err != nil {
		return err
	}
	defer d.Close()
	state := d.State()
	rows, proof, err := d.Snapshot().ProveRange(lo, hi)
	if err != nil {
		return err
	}
	root := state.Root // local self-check unless -root supplies an accepted anchor
	if opts.ExpectedRoot != nil {
		root = *opts.ExpectedRoot
	}
	if err := (engine.Verifier{}).VerifyRange(root, state, lo, hi, rows, proof); err != nil {
		return err
	}
	fmt.Printf("opened records=%d frozen=%d active=%d root=%x\n", state.TotalRecords, state.FrozenCount(), state.ActiveState.RecordCount, state.Root)
	fmt.Printf("range rows=%d verified=true supplied_anchor=%t witness_payload=%dB\n", len(rows), opts.ExpectedRoot != nil, proof.PayloadBytes())
	return nil
}
