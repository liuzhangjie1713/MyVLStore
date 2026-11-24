package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"VLStore/disktable"
	"VLStore/engine"
)

func TestWriteOptimizationConfiguration(t *testing.T) {
	for _, flags := range []string{"none", "parallel", "overlap", "reuse", "auth", "parallel,overlap,reuse,auth"} {
		cfg, err := engineConfig(options{Profile: "controlled", HashWorkers: 2, WriteOptimizations: flags})
		if err != nil || cfg.ValueHashWorkers != 2 || cfg.Algorithm != 1 {
			t.Fatal("invalid effective write configuration", flags, cfg, err)
		}
		if flags == "none" && cfg.WriteOptimizations != 0 || flags == "parallel,overlap,reuse,auth" && cfg.WriteOptimizations != engine.AllWriteOptimizations {
			t.Fatal("incorrect optimization flags", flags, cfg)
		}
	}
	for _, flags := range []string{"unknown", "none,parallel"} {
		if _, err := engineConfig(options{Profile: "controlled", WriteOptimizations: flags}); err == nil {
			t.Fatal("accepted invalid optimization flags", flags)
		}
	}
	if err := run([]string{"generate", "-output", filepath.Join(t.TempDir(), "invalid.json"), "-value-hash-workers", "0"}); err == nil {
		t.Fatal("accepted zero hash workers")
	}
}

func TestInputIsIndependentOfBatching(t *testing.T) {
	want := make([][]byte, 259)
	for _, batch := range []int{1, 7, 100, 1000} {
		o := options{Records: 259, Batch: batch, ValueSize: 33, Seed: 29}
		rows := inputBuffer(o)
		for first := uint64(0); first < o.Records; {
			n := min(uint64(len(rows)), o.Records-first)
			fillBatch(rows[:int(n)], first, o.Seed)
			for i, row := range rows[:int(n)] {
				index := int(first) + i
				if row.Key != key(uint64(index)) {
					t.Fatal("incorrect key", index)
				}
				if batch == 1 {
					want[index] = bytes.Clone(row.Value)
				} else if !bytes.Equal(row.Value, want[index]) {
					t.Fatal("batch changed generated data", batch, index)
				}
			}
			first += n
		}
	}
}

func TestBuildReopenAndFullOracle(t *testing.T) {
	dir := t.TempDir()
	o := options{Directory: filepath.Join(dir, "database"), Output: filepath.Join(dir, "write.json"),
		Profile: "controlled", Records: 32768 + 13, Batch: 1000, ValueSize: 33, Seed: 43}
	result, err := build(o)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "success" || result.AcceptedRecords != o.Records ||
		result.State.FrozenCount() != 1 || result.State.ActiveState.RecordCount != 13 {
		t.Fatal("wrong saved state", result.Status, result.State)
	}
	if err := writeJSON(o.Output, result); err != nil {
		t.Fatal(err)
	}
	v, err := verify(o.Output)
	if err != nil || v.Status != "success" || v.VerifiedRecords != o.Records || v.RootHex != result.RootHex {
		t.Fatal("full verification failed", v, err)
	}
	info, err := os.Stat(result.LatencyFile)
	if err != nil || info.Size() != int64(result.BatchLatencyNS.Count*8) {
		t.Fatal("lost latency samples", info, err)
	}
	if result.BatchLatencyNS.Count != 33 || result.BatchLatencyNS.P99Reliable {
		t.Fatal("wrong batch sample count", result.BatchLatencyNS)
	}
	// Frozen body corruption is not detected by Open alone.
	path := filepath.Join(o.Directory, "000001.vlog")
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	const bodyOffset = disktable.ValueFileHeaderBytes + disktable.FragmentHeaderBytes + 20
	if _, err := f.ReadAt(b[:], bodyOffset); err != nil {
		t.Fatal(err)
	}
	b[0] ^= 1
	if _, err := f.WriteAt(b[:], bodyOffset); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := verify(o.Output); err == nil {
		t.Fatal("accepted corrupted persisted body")
	}
}

func TestExistingArtifactsArePreserved(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "result.json")
	sentinel := []byte("existing experimental result")
	if err := os.WriteFile(output, sentinel, 0600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"generate", "-output", output, "-records", "1"}); err == nil {
		t.Fatal("accepted existing result path")
	}
	got, err := os.ReadFile(output)
	if err != nil || !bytes.Equal(got, sentinel) {
		t.Fatal("changed existing result", err)
	}
}

func TestBuildWithDurableBatches(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		sync bool
	}{
		{name: "default", sync: true},
		{name: "checkpoint", args: []string{"-sync-writes=false"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			output := filepath.Join(dir, "write.json")
			args := []string{"build", "-dir", filepath.Join(dir, "database"), "-output", output,
				"-records", "1000", "-batch", "100", "-value-size", "0"}
			if err := run(append(args, tc.args...)); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			var result buildResult
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			if result.Configuration.SyncWrites != tc.sync || result.Configuration.NoSync || result.AfterStats.BatchFragments != 10 {
				t.Fatal("incorrect durability metadata", result.Configuration, result.AfterStats.BatchFragments)
			}
			check, err := verify(output)
			if err != nil || check.VerifiedRecords != 1000 {
				t.Fatal(check, err)
			}
		})
	}
}
