package bmb

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"testing"
)

func compactTree(t testing.TB, algorithm Algorithm, oldN, nextN int, values ValueStore) (*View, State, *Tree) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Algorithm, cfg.MaxRecords = algorithm, uint64(nextN+31)/32*32
	if cfg.MaxRecords == 0 {
		cfg.MaxRecords = 32
	}
	tree, err := New(9, 200, cfg, values)
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]Record, nextN)
	for i := range rows {
		rows[i] = Record{Key: NewKey(uint64(i/16), uint64(i%16)), Value: []byte{byte(i)}}
	}
	if oldN > 0 {
		if err := tree.AppendBatch(rows[:oldN]); err != nil {
			t.Fatal(err)
		}
	}
	old := tree.State()
	if nextN > oldN {
		if err := tree.AppendBatch(rows[oldN:]); err != nil {
			t.Fatal(err)
		}
	}
	return tree.AcquireView(), old, tree
}

func cloneCompact(p ConsistencyProof) ConsistencyProof {
	p.Prefix = append([]Digest(nil), p.Prefix...)
	p.Suffix = append([]Digest(nil), p.Suffix...)
	p.Keys = append([]Key(nil), p.Keys...)
	return p
}

func TestCompactConsistencyAgainstLegacy(t *testing.T) {
	cases := [][2]int{{0, 98}, {1, 31}, {3, 32}, {31, 33}, {32, 33}, {32, 64},
		{63, 70}, {64, 70}, {70, 98}, {992, 1024}, {1023, 1024}, {1024, 1056},
		{1055, 32800}, {32736, 32800}, {32767, 32800}, {32768, 32800}}
	for _, algorithm := range []Algorithm{SHA256, BLAKE3} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%d/%d-%d", algorithm, tc[0], tc[1]), func(t *testing.T) {
				v, old, _ := compactTree(t, algorithm, tc[0], tc[1], nil)
				p, err := v.ProveConsistency(old)
				if err != nil {
					t.Fatal(err)
				}
				legacy, err := v.proveConsistencyLegacy(old)
				if err != nil {
					t.Fatal(err)
				}
				if err := VerifyConsistency(old.Root, old, v.state.Root, v.state, p); err != nil {
					t.Fatal(err)
				}
				if err := verifyConsistencyLegacy(old.Root, old, v.state.Root, v.state, legacy); err != nil {
					t.Fatal(err)
				}
				if p.PayloadBytes() > legacy.PayloadBytes() {
					t.Fatalf("proof grew: compact=%d legacy=%d", p.PayloadBytes(), legacy.PayloadBytes())
				}
				if tc == [2]int{992, 1024} && (len(p.Prefix) != 5 || len(p.Suffix) != 1 || len(p.Keys) != 0 || p.PayloadBytes() != 193) {
					t.Fatal("31-slot prefix not aggregated into 5 hashes")
				}
				encoded, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				var decoded ConsistencyProof
				if err := json.Unmarshal(encoded, &decoded); err != nil {
					t.Fatal(err)
				}
				if err := VerifyConsistency(old.Root, old, v.state.Root, v.state, decoded); err != nil {
					t.Fatal(err)
				}
				t.Logf("%d -> %d: %d -> %d bytes; hashes=%d+%d keys=%d", tc[0], tc[1], legacy.PayloadBytes(), p.PayloadBytes(), len(p.Prefix), len(p.Suffix), len(p.Keys))
			})
		}
	}
}

func TestCompactConsistencyTampering(t *testing.T) {
	for _, algorithm := range []Algorithm{SHA256, BLAKE3} {
		for _, tc := range [][2]int{{3, 32}, {32, 64}, {70, 98}, {992, 1024}, {70, 32800}} {
			v, old, _ := compactTree(t, algorithm, tc[0], tc[1], nil)
			proof, err := v.ProveConsistency(old)
			if err != nil {
				t.Fatal(err)
			}
			reject := func(bad ConsistencyProof) {
				t.Helper()
				if VerifyConsistency(old.Root, old, v.state.Root, v.state, bad) == nil {
					t.Fatalf("accepted changed proof %d -> %d", tc[0], tc[1])
				}
			}
			for _, kind := range []string{"prefix", "suffix", "keys"} {
				length := len(proof.Prefix)
				if kind == "suffix" {
					length = len(proof.Suffix)
				} else if kind == "keys" {
					length = len(proof.Keys)
				}
				for i := 0; i < length; i++ {
					bad := cloneCompact(proof)
					switch kind {
					case "prefix":
						bad.Prefix[i][0] ^= 1
					case "suffix":
						bad.Suffix[i][0] ^= 1
					case "keys":
						bad.Keys[i][15] ^= 1
					}
					reject(bad)
				}
				bad := cloneCompact(proof)
				switch kind {
				case "prefix":
					bad.Prefix = append(bad.Prefix, Digest{})
				case "suffix":
					bad.Suffix = append(bad.Suffix, Digest{})
				case "keys":
					bad.Keys = append(bad.Keys, Key{})
				}
				reject(bad)
				if length > 0 {
					bad = cloneCompact(proof)
					switch kind {
					case "prefix":
						bad.Prefix = bad.Prefix[:length-1]
					case "suffix":
						bad.Suffix = bad.Suffix[:length-1]
					case "keys":
						bad.Keys = bad.Keys[:length-1]
					}
					reject(bad)
				}
			}
			if len(proof.Prefix) > 1 {
				bad := cloneCompact(proof)
				bad.Prefix[0], bad.Prefix[1] = bad.Prefix[1], bad.Prefix[0]
				reject(bad)
			}
			if tc == [2]int{992, 1024} {
				bad := cloneCompact(proof)
				bad.Prefix[0] = v.page(0, 0).hash(1) // page root is not an internal micro aggregate
				reject(bad)
			}
			bad := cloneCompact(proof)
			bad.Version = 1
			reject(bad)
		}
	}
}

type consistencyNoReads struct{ MemoryValues }

func (*consistencyNoReads) Read(RecordRef) (Record, error) {
	return Record{}, errors.New("consistency proof must not read values")
}

func TestCompactConsistencyIndexOnly(t *testing.T) {
	v, old, _ := compactTree(t, SHA256, 1055, 32800, new(consistencyNoReads))
	p, err := v.ProveConsistency(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyConsistency(old.Root, old, v.state.Root, v.state, p); err != nil {
		t.Fatal(err)
	}
}

func TestCompactRejectsRewrittenMain(t *testing.T) {
	for _, oldN := range []int{32, 64, 992, 1024} {
		_, old, _ := compactTree(t, SHA256, oldN, oldN+32, nil)
		// Build an authenticated new state with the same component identity
		// but a changed historical value.
		cfg := DefaultConfig()
		cfg.MaxRecords = uint64(oldN + 32)
		other, err := New(9, 200, cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		rows := make([]Record, oldN+32)
		for i := range rows {
			rows[i] = Record{Key: NewKey(uint64(i/16), uint64(i%16)), Value: []byte{byte(i)}}
		}
		rows[0].Value = []byte("rewritten")
		if err := other.AppendBatch(rows); err != nil {
			t.Fatal(err)
		}
		v := other.AcquireView()
		proof, err := v.ProveConsistency(old)
		if err != nil {
			t.Fatal(err)
		}
		if VerifyConsistency(old.Root, old, v.state.Root, v.state, proof) == nil {
			t.Fatalf("accepted rewritten Main at %d", oldN)
		}
	}
}

func planState(n uint64) State {
	s := State{Version: ProtocolVersion, Algorithm: SHA256, MaxRecords: MaxRecords, ComponentID: 1, RecordCount: n}
	if n > 0 {
		s.MinKey, s.MaxKey = KeyFromUint64(1), KeyFromUint64(n)
		s.MainMaxKey = KeyFromUint64(n / Capacity * Capacity)
	}
	return s
}

// Counts-only plans exercise maximum-capacity topology without allocating or
// hashing a million-record tree. This is a size regression sample, not a proof
// that every possible pair satisfies a particular byte bound.
func TestCompactPlanSizeSamples(t *testing.T) {
	rng := rand.New(rand.NewSource(471))
	cases := [][2]uint64{{MaxRecords - 32, MaxRecords}, {1, MaxRecords - 1}, {MaxRecords - 1, MaxRecords}}
	for i := 0; i < 2000; i++ {
		a := uint64(rng.Intn(MaxRecords-1) + 1)
		b := a + 1 + uint64(rng.Intn(MaxRecords-int(a)))
		cases = append(cases, [2]uint64{a, b})
	}
	maxBytes := 0
	for _, tc := range cases {
		plan, err := newConsistencyPlan(planState(tc[0]), planState(tc[1]))
		if err != nil {
			t.Fatal(err)
		}
		size := 1 + 32*(len(plan.prefix)+len(plan.suffix)) + 16*len(plan.keyEnds)
		legacy := 1 + 48*(len(legacyChunks(0, tc[0]))+len(legacyChunks(tc[0], tc[1])))
		if size > legacy {
			t.Fatalf("plan grew at %v: %d > %d", tc, size, legacy)
		}
		if size > maxBytes {
			maxBytes = size
		}
		if tc == [2]uint64{MaxRecords - 32, MaxRecords} || tc == [2]uint64{1, MaxRecords - 1} {
			t.Logf("%d -> %d: %d -> %d bytes (topology count)", tc[0], tc[1], legacy, size)
		}
	}
	t.Logf("largest sampled plan: %d bytes", maxBytes)
}

// Opt-in because a populated maximum-capacity Arena uses about 132 MiB, plus
// values and temporary batches. Retain descriptors, not historical Views.
func TestCompactFullCapacity(t *testing.T) {
	if os.Getenv("VLSTORE_FULL_CAPACITY") != "1" {
		t.Skip("set VLSTORE_FULL_CAPACITY=1 to build a 2^20-record component")
	}
	tree, err := New(1, 0, DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	states := make(map[uint64]State)
	verify := func(oldN uint64, limit int) {
		t.Helper()
		old, next := states[oldN], tree.State()
		proof, err := tree.AcquireView().ProveConsistency(old)
		if err != nil {
			t.Fatal(err)
		}
		if err := VerifyConsistency(old.Root, old, next.Root, next, proof); err != nil {
			t.Fatal(err)
		}
		if proof.PayloadBytes() > limit {
			t.Fatalf("size regression: %d > %d", proof.PayloadBytes(), limit)
		}
		t.Logf("verified %d -> %d: %d bytes", oldN, next.RecordCount, proof.PayloadBytes())
	}
	var pos uint64
	for _, stop := range []uint64{1, MaxRecords - 32, MaxRecords - 1, MaxRecords} {
		for pos < stop {
			count := min64(1024, stop-pos)
			rows := make([]Record, int(count))
			for i := range rows {
				key := pos + uint64(i) + 1
				rows[i] = Record{Key: KeyFromUint64(key), Value: []byte{byte(key)}}
			}
			if err := tree.AppendBatch(rows); err != nil {
				t.Fatal(err)
			}
			pos += count
		}
		states[pos] = tree.State()
		if pos == MaxRecords-1 {
			verify(1, 721)
		}
	}
	verify(1, 721)
	verify(MaxRecords-32, 513)
	verify(MaxRecords-1, 673)
	if !tree.AcquireView().Frozen() {
		t.Fatal("maximum-capacity component did not freeze")
	}
}

func BenchmarkConsistencyFormats(b *testing.B) {
	for _, tc := range [][2]int{{70, 98}, {992, 1024}, {1055, 32800}, {32736, 32800}} {
		b.Run(fmt.Sprintf("%d-%d", tc[0], tc[1]), func(b *testing.B) {
			v, old, _ := compactTree(b, SHA256, tc[0], tc[1], nil)
			compact, err := v.ProveConsistency(old)
			if err != nil {
				b.Fatal(err)
			}
			legacy, err := v.proveConsistencyLegacy(old)
			if err != nil {
				b.Fatal(err)
			}
			for _, format := range []string{"Legacy", "Compact"} {
				b.Run(format+"/Generate", func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						if format == "Legacy" {
							_, err = v.proveConsistencyLegacy(old)
						} else {
							_, err = v.ProveConsistency(old)
						}
						if err != nil {
							b.Fatal(err)
						}
					}
				})
				b.Run(format+"/Verify", func(b *testing.B) {
					b.ReportAllocs()
					if format == "Legacy" {
						b.ReportMetric(float64(legacy.PayloadBytes()), "witness-B")
					} else {
						b.ReportMetric(float64(compact.PayloadBytes()), "witness-B")
					}
					for i := 0; i < b.N; i++ {
						if format == "Legacy" {
							err = verifyConsistencyLegacy(old.Root, old, v.state.Root, v.state, legacy)
						} else {
							err = VerifyConsistency(old.Root, old, v.state.Root, v.state, compact)
						}
						if err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		})
	}
}
