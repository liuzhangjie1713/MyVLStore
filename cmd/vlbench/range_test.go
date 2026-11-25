package main

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"VLStore/engine"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

func TestRangeCodecCompleteRowsAndProofs(t *testing.T) {
	cfg := engine.DefaultConfig(t.TempDir())
	layout, err := bmbtree.MemoryLayoutForRecords(96)
	if err != nil {
		t.Fatal(err)
	}
	cfg.WriteBufferSize = layout.Size()
	cfg.CreateIfMissing = true
	cfg.Flush.NoSync = true
	e, err := engine.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	o := options{Records: 96*10 + 19, Batch: 96*10 + 19, ValueSize: 33, Seed: 17}
	input := inputBuffer(o)
	fillBatch(input, 0, 17)
	if _, err = e.AppendBatch(input); err != nil {
		t.Fatal(err)
	}
	state, err := e.Checkpoint(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	requests := []rangeRequest{{Lo: key(0), Hi: key(o.Records - 1), Count: o.Records}}
	for _, mode := range []string{"uniform", "frozen", "within", "cross", "aligned", "offset", "latest", "empty_inside", "empty_gap", "empty_outside"} {
		r := uint64(16)
		if mode == "aligned" || mode == "offset" {
			r = 96 * 2
		}
		if len(mode) > 5 && mode[:5] == "empty" {
			r = 0
		}
		q, err := rangeAt(mode, 29, 123, o.Records, 96, r)
		if err != nil {
			t.Fatal(mode, err)
		}
		requests = append(requests, q)
	}
	for _, q := range requests {
		rows, p, err := e.Snapshot().ProveRange(q.Lo, q.Hi)
		if err != nil {
			t.Fatal(err)
		}
		frame, pb, rb, err := encodeRange(state, rows, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(frame) != 321+pb+rb || rb != 8+len(rows)*(20+33) {
			t.Fatal("incorrect range frame size")
		}
		response, err := decodeRange(frame)
		if err != nil {
			t.Fatal(err)
		}
		if response.State != state || len(response.Rows) != len(rows) {
			t.Fatal("lost state or rows")
		}
		check := func(r []model.Record, p engine.RangeProof) error {
			return (engine.Verifier{}).VerifyRange(state.Root, response.State, q.Lo, q.Hi, r, p)
		}
		if err = check(response.Rows, response.Proof); err != nil {
			t.Fatal(err)
		}
		for stop := 0; stop < min(400, len(frame)); stop++ {
			if _, err = decodeRange(frame[:stop]); err == nil {
				t.Fatal("accepted truncated frame", stop)
			}
		}
		for _, stop := range []int{len(frame) / 2, len(frame) - 1} {
			if _, err = decodeRange(frame[:stop]); err == nil {
				t.Fatal("accepted truncated rows or proof")
			}
		}
		if len(rows) > 0 {
			rows[0].Value[0] ^= 1
			if err = check(response.Rows, response.Proof); err != nil {
				t.Fatal("wire response aliases server values")
			}
			if err = check(response.Rows[:len(response.Rows)-1], response.Proof); err == nil {
				t.Fatal("accepted omitted row")
			}
			frame[345] ^= 1
			bad, err := decodeRange(frame)
			if err != nil {
				t.Fatal(err)
			}
			if err = check(bad.Rows, bad.Proof); err == nil {
				t.Fatal("accepted tampered value")
			}
		}
	}
	// Cover two middle components exactly, with neighbors on both sides.
	rows, p, err := e.Snapshot().ProveRange(key(96), key(3*96-1))
	if err != nil {
		t.Fatal(err)
	}
	if p.Frozen == nil || len(p.Frozen.Parts) != 2 || p.Frozen.Before == nil || p.Frozen.After == nil {
		t.Fatal("expected two full components and two boundary descriptors")
	}
	_, pb, _, err := encodeRange(state, rows, p)
	if err != nil {
		t.Fatal(err)
	}
	// Version and section flags, positions and neighbor flags, part count,
	// index framing, plus two 64-byte boundaries and two 33-byte full parts.
	want := 3 + 18 + 4 + 8 + 2*64 + 2*33 + p.Frozen.Index.PayloadBytes()
	if pb != want || p.PayloadBytes() != pb-12 {
		t.Fatalf("proof encoded %d bytes, want %d", pb, want)
	}
}

func TestRangeDomainsAndBoundaryCounts(t *testing.T) {
	n, k := uint64(10000000), uint64(32768)
	for _, mode := range []string{"uniform", "frozen", "within", "cross", "aligned", "offset", "latest"} {
		r := uint64(1600)
		if mode == "aligned" || mode == "offset" {
			r = 4 * k
		}
		for i := uint64(0); i < 10000; i++ {
			q, err := rangeAt(mode, 43, i, n, k, r)
			if err != nil {
				t.Fatal(mode, err)
			}
			if q.Count != r || q.Start+r > n || q.Lo != key(q.Start) || q.Hi != key(q.Start+r-1) {
				t.Fatal(mode, q)
			}
			selected := (q.Start+r-1)/k - q.Start/k + 1
			switch mode {
			case "frozen":
				if q.Start+r > n/k*k {
					t.Fatal(q)
				}
			case "within":
				if selected != 1 {
					t.Fatal(q)
				}
			case "cross":
				if selected != 2 {
					t.Fatal(q)
				}
			case "aligned":
				if q.Start%k != 0 || selected != r/k {
					t.Fatal(q)
				}
			case "offset":
				if q.Start%k != k/2 || selected != r/k+1 {
					t.Fatal(q)
				}
			case "latest":
				if q.Start+r != n {
					t.Fatal(q)
				}
			}
		}
	}
}

func TestRangeRunnerReadonlyAndCPUReplay(t *testing.T) {
	dir := t.TempDir()
	o := options{Directory: filepath.Join(dir, "db"), Output: filepath.Join(dir, "write.json"),
		Profile: "controlled", Records: 3*32768 + 33, Batch: 100, ValueSize: 33, Seed: 17}
	saved, err := build(o)
	if err != nil {
		t.Fatal(err)
	}
	if err = writeJSON(o.Output, saved); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(o.Directory, "range.json")
	if err = run([]string{"range", "-input", o.Output, "-output", inside, "-queries", "1"}); err == nil {
		t.Fatal("accepted result inside database")
	}
	if _, err = os.Stat(inside); !os.IsNotExist(err) {
		t.Fatal("range preflight wrote into database")
	}
	for _, mode := range []string{"uniform", "frozen", "within", "cross", "aligned", "offset", "latest", "empty_inside", "empty_gap", "empty_outside"} {
		r := uint64(16)
		if mode == "aligned" || mode == "offset" {
			r = 32768
		}
		if len(mode) > 5 && mode[:5] == "empty" {
			r = 0
		}
		result, err := rangeQuery(rangeOptions{Input: o.Output, Output: filepath.Join(dir, mode+".json"), Mode: mode,
			Rows: r, Queries: 3, Warmup: 2, Seed: 29, CPUQueries: 2})
		if err != nil || result.Status != "success" || result.VerifiedQueries != 3 {
			t.Fatal(mode, err)
		}
		if result.ReturnedRecords != 3*r || result.BodyBytes.Sum != 3*r*33 {
			t.Fatal("incorrect returned bytes", mode)
		}
		if result.ResponseBytes.Sum != 321*3+result.ResultEncodedBytes.Sum+result.ProofEncodedBytes.Sum {
			t.Fatal("incorrect wire size")
		}
		if result.Histograms["local"].Count != 3 || result.CPU.Queries != 2 {
			t.Fatal("missing measurements")
		}
		if mode == "aligned" && result.FullComponents.Mean != 1 {
			t.Fatal("lost nil local proof")
		}
		if mode == "offset" && (result.FullComponents.Mean != 0 || result.SelectedComponents.Mean != 2) {
			t.Fatal("wrong offset coverage")
		}
		data, err := os.ReadFile(result.SampleFile)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) != 128*3 || binary.LittleEndian.Uint64(data[:8]) != 0 {
			t.Fatal("lost range samples")
		}
	}
}
