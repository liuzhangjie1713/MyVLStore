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
	mode := flag.String("mode", "build", "build or read")
	dir := flag.String("dir", "", "dataset directory (fresh for build)")
	n := flag.Int("records", 320, "records to generate")
	capacity := flag.Uint64("capacity", 96, "records per component")
	batch := flag.Int("batch", 70, "write batch size")
	algorithm := flag.String("hash", "sha256", "sha256 or blake3")
	rootHex := flag.String("root", "", "independently retained checkpoint root; optional for local self-check")
	lo := flag.Uint64("lo", 0, "inclusive numeric query key")
	hi := flag.Uint64("hi", 1000, "inclusive numeric query key")
	flag.Parse()
	if *dir == "" {
		log.Fatal("-dir is required")
	}
	var err error
	switch *mode {
	case "build":
		err = build(*dir, *n, *batch, *capacity, *algorithm)
	case "read":
		err = read(*dir, *rootHex, model.KeyFromUint64(*lo), model.KeyFromUint64(*hi))
	default:
		err = errors.New("mode must be build or read")
	}
	if err != nil {
		log.Fatal(err)
	}
}
func build(dir string, n, batch int, capacity uint64, algorithm string) error {
	if n < 0 || batch < 1 {
		return errors.New("records must be nonnegative and batch positive")
	}
	cfg := engine.DefaultConfig(dir)
	cfg.Memory.MaxRecords = capacity
	switch algorithm {
	case "sha256":
	case "blake3":
		cfg.Memory.Algorithm = model.BLAKE3
	default:
		return errors.New("unknown hash")
	}
	e, err := engine.Open(cfg)
	if err != nil {
		return err
	}
	defer e.Close()
	for first := 0; first < n; {
		end := min(n, first+batch)
		rows := make([]model.Record, end-first)
		for i := range rows {
			index := first + i
			rows[i] = model.Record{Key: model.KeyFromUint64(uint64(index) * 2), Value: []byte(fmt.Sprintf("log-%d", index))}
		}
		if _, err := e.AppendBatch(rows); err != nil {
			return err
		}
		first = end
	}
	saved, err := e.SaveDataset(context.Background())
	if err != nil {
		return err
	}
	if err := e.Close(); err != nil {
		return err
	}
	fmt.Printf("saved records=%d frozen=%d active=%d root=%x\n", saved.TotalRecords, saved.FrozenCount(), saved.ActiveState.RecordCount, saved.Root)
	return nil
}
func read(dir, rootHex string, lo, hi model.Key) error {
	opts := engine.DatasetOptions{}
	if rootHex != "" {
		data, err := hex.DecodeString(rootHex)
		if err != nil || len(data) != 32 {
			return errors.New("root must be 64 hexadecimal characters")
		}
		var root model.Digest
		copy(root[:], data)
		opts.ExpectedRoot = &root
	}
	d, err := engine.OpenDataset(dir, opts)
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
