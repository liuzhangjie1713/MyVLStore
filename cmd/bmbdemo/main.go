package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"VLStore/disktable"
	"VLStore/memtable"
	bmb "VLStore/memtable/bmbtree"
	"VLStore/model"
)

func main() {
	n := flag.Int("records", 4096, "number of ordered records")
	batch := flag.Int("batch", 32, "records per published batch")
	algorithm := flag.String("hash", "sha256", "sha256 or blake3")
	capacity := flag.Uint64("capacity", 0, "capacity; default rounds records up to a multiple of 32")
	valuesPath := flag.String("values", "", "optional Value File path; otherwise use memory")
	indexPath := flag.String("index", "", "optional frozen Index File output")
	flag.Parse()
	if *n <= 0 || *n > bmb.MaxRecords || *batch <= 0 {
		log.Fatal("require 1 <= records <= 2^20 and a positive batch")
	}
	cfg := memtable.DefaultConfig()
	if *capacity == 0 {
		cfg.MaxRecords = (uint64(*n) + 31) / 32 * 32
	} else {
		cfg.MaxRecords = *capacity
	}
	switch *algorithm {
	case "sha256":
		cfg.Algorithm = model.SHA256
	case "blake3":
		cfg.Algorithm = model.BLAKE3
	default:
		log.Fatal("hash must be sha256 or blake3")
	}
	var store memtable.ValueStore
	if *valuesPath != "" {
		f, err := disktable.OpenValueFile(*valuesPath)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		store = f
	}
	tree, err := bmb.New(1, 0, cfg, store)
	if err != nil {
		log.Fatal(err)
	}
	var table memtable.MemTable = tree
	verifier := bmb.Verifier{}
	rows := make([]model.Record, *n)
	for i := range rows {
		rows[i] = model.Record{Key: model.KeyFromUint64(uint64(i)), Value: []byte(fmt.Sprintf("log-%d", i))}
	}
	old := table.Snapshot().Checkpoint()
	captured := false
	start := time.Now()
	for pos := 0; pos < len(rows); {
		end := pos + *batch
		if end > len(rows) {
			end = len(rows)
		}
		if err := table.AppendBatch(rows[pos:end]); err != nil {
			log.Fatal(err)
		}
		pos = end
		if !captured && pos >= len(rows)/2 {
			old = table.Snapshot().Checkpoint()
			captured = true
		}
	}
	elapsed := time.Since(start)
	v := table.Snapshot()
	state := v.Checkpoint()
	// This in-process demo obtains anchors from its trusted writer. A remote
	// client must obtain these roots independently of unverified server State.
	trustedRoot, trustedOldRoot := state.RootDigest(), old.RootDigest()
	lo := *n - 10
	if lo < 0 {
		lo = 0
	}
	hi := *n - 1
	result, rp, err := v.ProveRange(rows[lo].Key, rows[hi].Key)
	if err != nil {
		log.Fatal(err)
	}
	if err := verifier.VerifyRange(trustedRoot, state, rows[lo].Key, rows[hi].Key, result, rp); err != nil {
		log.Fatal(err)
	}
	cp, err := v.ProveConsistency(old)
	if err != nil {
		log.Fatal(err)
	}
	if err := verifier.VerifyConsistency(trustedOldRoot, old, trustedRoot, state, cp); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("records=%d batch=%d hash=%s frozen=%t append=%s\n", *n, *batch, *algorithm, v.Frozen(), elapsed)
	fmt.Printf("root=%x\n", state.RootDigest())
	fmt.Printf("range rows=%d verified=true witness_payload=%dB\n", len(result), rp.PayloadBytes())
	fmt.Printf("consistency %d->%d verified=true proof_version=%d witness_payload=%dB\n", old.Count(), v.Count(), cp.FormatVersion(), cp.PayloadBytes())
	fmt.Printf("last_batch_stats=%+v\n", tree.AcquireView().Stats())
	if *indexPath != "" {
		if !v.Frozen() {
			log.Fatal("Index export requires records == capacity (and a multiple of 32)")
		}
		exporter, ok := v.(interface{ WriteIndexFile(*os.File) (int64, error) })
		if !ok {
			log.Fatal(memtable.ErrUnsupported)
		}
		f, err := os.Create(*indexPath)
		if err != nil {
			log.Fatal(err)
		}
		n, err := exporter.WriteIndexFile(f)
		closeErr := f.Close()
		if err != nil {
			log.Fatal(err)
		}
		if closeErr != nil {
			log.Fatal(closeErr)
		}
		fmt.Printf("index=%s bytes=%d\n", *indexPath, n)
	}
}
