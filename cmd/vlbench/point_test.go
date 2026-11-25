package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"VLStore/engine"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

func TestPointCodecAuthenticatesRoundTrips(t *testing.T) {
	for _, n := range []int{0, 1, 70, 288, 338} {
		t.Run(fmt.Sprintf("n%d", n), func(t *testing.T) {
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
			o := options{Records: uint64(max(1, n)), Batch: max(1, n), ValueSize: 33, Seed: 17}
			rows := inputBuffer(o)
			if n > 0 {
				fillBatch(rows, 0, 17)
				if _, err = e.AppendBatch(rows[:n]); err != nil {
					t.Fatal(err)
				}
			}
			s := e.Snapshot()
			state := s.State()
			for _, k := range []uint64{0, 1, 2, 3, 63, 65, 129, 193, uint64(2 * n), uint64(2 * (n + 1))} {
				q := model.KeyFromUint64(k)
				row, found, p, err := s.ProveGet(q)
				if err != nil {
					t.Fatal(err)
				}
				frame, proofBytes, err := encodePoint(state, row, found, p)
				if err != nil {
					t.Fatal(err)
				}
				resultBytes := 0
				if found {
					resultBytes = 20 + len(row.Value)
				}
				if len(frame) != 321+resultBytes+proofBytes {
					t.Fatal("wrong encoded byte accounting")
				}
				r, err := decodePoint(frame)
				if err != nil {
					t.Fatal(err)
				}
				if r.State != state || r.Found != found {
					t.Fatal("lost checkpoint or found flag")
				}
				if err = (engine.Verifier{}).VerifyGet(state.Root, r.State, q, r.Row, r.Found, r.Proof); err != nil {
					t.Fatal(err)
				}
				if found {
					if r.Proof.Version != engine.PointHitProofVersion || r.Proof.Frozen != nil && (r.Proof.Frozen.Before != nil || r.Proof.Frozen.After != nil) {
						t.Fatal("hit did not use single-component inclusion")
					}
				} else if r.Proof.Version != engine.RangeProofVersion {
					t.Fatal("miss did not use a range proof")
				}
				for stop := 0; stop < len(frame); stop++ {
					if _, err = decodePoint(frame[:stop]); err == nil {
						t.Fatal("accepted truncated response", stop)
					}
				}
				if found {
					row.Value[0] ^= 1
					if err = (engine.Verifier{}).VerifyGet(state.Root, r.State, q, r.Row, r.Found, r.Proof); err != nil {
						t.Fatal("encoded response aliases server value")
					}
					frame[337] ^= 1
					r, err = decodePoint(frame)
					if err != nil {
						t.Fatal(err)
					}
					if err = (engine.Verifier{}).VerifyGet(state.Root, r.State, q, r.Row, r.Found, r.Proof); err == nil {
						t.Fatal("accepted tampered response body")
					}
				}
			}
			if n > 0 {
				lo, hi := rows[0].Key, rows[n-1].Key
				all, p, err := s.ProveRange(lo, hi)
				if err != nil {
					t.Fatal(err)
				}
				frame, _, err := encodePoint(state, model.Record{}, false, p)
				if err != nil {
					t.Fatal(err)
				}
				r, err := decodePoint(frame)
				if err != nil {
					t.Fatal(err)
				}
				if err = (engine.Verifier{}).VerifyRange(state.Root, r.State, lo, hi, all, r.Proof); err != nil {
					t.Fatal("lost full-coverage nil proof semantics", err)
				}
			}
		})
	}
}

func TestPointHistogramBoundsAndCounts(t *testing.T) {
	h := new(nsHistogram)
	for n := uint64(1); n <= 100000; n++ {
		h.add(n)
	}
	s := h.summary()
	if s.Count != 100000 || s.Mean != 50000.5 || s.Min != 1 || s.Max != 100000 {
		t.Fatal(s)
	}
	for exact, upper := range map[uint64]uint64{50000: s.P50, 95000: s.P95, 99000: s.P99} {
		if upper < exact || float64(upper-exact) > float64(exact)/256+1 {
			t.Fatal("histogram precision", exact, upper)
		}
	}
	var count uint64
	for _, b := range s.Bins {
		count += b.Count
	}
	if count != s.Count {
		t.Fatal("histogram dropped requests")
	}
	for _, n := range []uint64{0, 1, 255, 256, 511, 512, 1023, 1024, 1 << 63, math.MaxUint64} {
		if histogramUpper(histogramIndex(n)) < n {
			t.Fatal("invalid bucket upper bound", n)
		}
	}
}

func TestPointClassesMatchTheirDomains(t *testing.T) {
	n, k := uint64(1000000), uint64(32768)
	for _, class := range []string{"uniform", "frozen", "active", "inside_miss", "gap_miss", "outside_miss"} {
		for i := uint64(0); i < 10000; i++ {
			q, err := requestAt(class, 29, i, n, k)
			if err != nil {
				t.Fatal(err)
			}
			numeric := binary.BigEndian.Uint64(q.Key[8:])
			switch class {
			case "uniform":
				if !q.Found || q.Index >= n {
					t.Fatal(q)
				}
			case "frozen":
				if !q.Found || q.Index >= n/k*k {
					t.Fatal(q)
				}
			case "active":
				if !q.Found || q.Index < n/k*k || q.Index >= n {
					t.Fatal(q)
				}
			case "inside_miss":
				if q.Found || numeric%2 != 1 || numeric <= 2 || numeric >= 2*n || ((numeric-1)/2)%k == 0 {
					t.Fatal(q)
				}
			case "gap_miss":
				if q.Found || numeric%2 != 1 || ((numeric-1)/2)%k != 0 || numeric >= 2*(n/k*k) {
					t.Fatal(q)
				}
			case "outside_miss":
				if q.Found || numeric >= 2 && numeric <= 2*n {
					t.Fatal(q)
				}
			}
		}
	}
}

func TestPointRunnerReadsSavedDataWithoutChangingIt(t *testing.T) {
	dir := t.TempDir()
	o := options{Directory: filepath.Join(dir, "db"), Output: filepath.Join(dir, "write.json"),
		Profile: "controlled", Records: 32768*2 + 17, Batch: 100, ValueSize: 33, Seed: 17}
	saved, err := build(o)
	if err != nil {
		t.Fatal(err)
	}
	if err = writeJSON(o.Output, saved); err != nil {
		t.Fatal(err)
	}
	badOutput := filepath.Join(o.Directory, "query.json")
	before, _ := datasetMetadata(o.Directory)
	if err = run([]string{"point", "-input", o.Output, "-output", badOutput, "-queries", "1"}); err == nil {
		t.Fatal("accepted output inside the dataset")
	}
	if _, err = os.Stat(badOutput); !os.IsNotExist(err) {
		t.Fatal("point preflight changed the dataset")
	}
	after, _ := datasetMetadata(o.Directory)
	if before != after {
		t.Fatal("point preflight changed dataset metadata")
	}
	for _, class := range []string{"uniform", "frozen", "active", "inside_miss", "gap_miss", "outside_miss"} {
		p, err := point(pointOptions{Input: o.Output, Output: filepath.Join(dir, class+".json"),
			Class: class, Queries: 100, Warmup: 10, Seed: 29, CPUQueries: 100})
		if err != nil || p.Status != "success" || p.VerifiedQueries != 100 {
			t.Fatal(class, p.Status, err)
		}
		if p.Histograms["local"].Count != 100 || p.ProofEncodedBytes.Count != 100 || p.CPU.Queries != 100 {
			t.Fatal("missing measurements")
		}
		if p.ResponseBytes.Sum != 321*p.VerifiedQueries+p.ProofEncodedBytes.Sum+p.ResultEncodedBytes.Sum {
			t.Fatal("wrong response accounting")
		}
	}
}
