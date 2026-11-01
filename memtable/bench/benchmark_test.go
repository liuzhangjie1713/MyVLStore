package bench

import (
	"errors"
	"fmt"
	"testing"

	"VLStore/internal/testutil"
	"VLStore/memtable"
	"VLStore/model"
)

// One op is a complete component: constructor, owned values, value hashes,
// publication and index maintenance. It is not an index-only write benchmark.
func BenchmarkAppend(b *testing.B) {
	const n = 32768
	rows := testutil.OrderedRecords(n, 128)
	for _, impl := range Implementations() {
		for _, algorithm := range []model.Algorithm{model.SHA256, model.BLAKE3} {
			for _, batch := range []int{1, 8, 32, 64, 256, 1024} {
				b.Run(fmt.Sprintf("%s/hash%d/batch%d", impl.Name, algorithm, batch), func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(n * 128)
					for i := 0; i < b.N; i++ {
						table := mustTable(b, impl, algorithm, n, nil)
						if err := testutil.AppendInBatches(table, rows, batch); err != nil {
							b.Fatal(err)
						}
					}
					b.ReportMetric(float64(n*b.N)/b.Elapsed().Seconds(), "records/s")
					b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(n*b.N), "ns/record")
				})
			}
		}
	}
}

func BenchmarkVerifiedQuery(b *testing.B) {
	const n = 32768 + 13
	rows := testutil.OrderedRecords(n, 128)
	for _, impl := range Implementations() {
		for _, algorithm := range []model.Algorithm{model.SHA256, model.BLAKE3} {
			b.Run(fmt.Sprintf("%s/hash%d", impl.Name, algorithm), func(b *testing.B) {
				table := mustTable(b, impl, algorithm, 32800, nil)
				if err := testutil.AppendInBatches(table, rows, 256); err != nil {
					b.Fatal(err)
				}
				view := table.Snapshot()
				cp := view.Checkpoint()
				anchor := cp.RootDigest()
				for _, query := range []struct {
					name   string
					point  bool
					lo, hi model.Key
				}{
					{"HistoricalPoint", true, rows[5000].Key, rows[5000].Key},
					{"RecentPoint", true, rows[n-3].Key, rows[n-3].Key},
					{"Range128", false, rows[7000].Key, rows[7127].Key},
					{"CrossBoundary", false, rows[32760].Key, rows[n-1].Key},
					{"Missing", true, model.KeyFromUint64(999), model.KeyFromUint64(999)},
				} {
					b.Run(query.name, func(b *testing.B) {
						if query.point {
							benchmarkPointQuery(b, impl.Verifier, view, cp, query.lo)
							return
						}
						result, proof, err := view.ProveRange(query.lo, query.hi)
						if errors.Is(err, memtable.ErrUnsupported) {
							b.Skip("range proofs unsupported")
						}
						if err != nil {
							b.Fatal(err)
						}
						if err := impl.Verifier.VerifyRange(anchor, cp, query.lo, query.hi, result, proof); err != nil {
							b.Fatal(err)
						}
						b.Run("Generate", func(b *testing.B) {
							b.ReportAllocs()
							for i := 0; i < b.N; i++ {
								if _, _, err := view.ProveRange(query.lo, query.hi); err != nil {
									b.Fatal(err)
								}
							}
						})
						b.Run("Verify", func(b *testing.B) {
							b.ReportAllocs()
							b.ReportMetric(float64(proof.PayloadBytes()), "witness-B")
							for i := 0; i < b.N; i++ {
								if err := impl.Verifier.VerifyRange(anchor, cp, query.lo, query.hi, result, proof); err != nil {
									b.Fatal(err)
								}
							}
						})
					})
				}
			})
		}
	}
}

func benchmarkPointQuery(b *testing.B, verifier memtable.Verifier, view memtable.Snapshot, cp memtable.Checkpoint, key model.Key) {
	b.Helper()
	anchor := cp.RootDigest()
	row, found, proof, err := view.ProveGet(key)
	if errors.Is(err, memtable.ErrUnsupported) {
		b.Skip("point proofs unsupported")
	}
	if err != nil {
		b.Fatal(err)
	}
	if err := verifier.VerifyGet(anchor, cp, key, row, found, proof); err != nil {
		b.Fatal(err)
	}
	b.Run("Generate", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, _, err := view.ProveGet(key); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Verify", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(proof.PayloadBytes()), "witness-B")
		for i := 0; i < b.N; i++ {
			if err := verifier.VerifyGet(anchor, cp, key, row, found, proof); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkConsistency(b *testing.B) {
	rows := testutil.OrderedRecords(32800, 128)
	for _, impl := range Implementations() {
		for _, algorithm := range []model.Algorithm{model.SHA256, model.BLAKE3} {
			b.Run(fmt.Sprintf("%s/hash%d", impl.Name, algorithm), func(b *testing.B) {
				table := mustTable(b, impl, algorithm, 32800, nil)
				if err := table.AppendBatch(rows[:1055]); err != nil {
					b.Fatal(err)
				}
				old := table.Snapshot().Checkpoint()
				if err := table.AppendBatch(rows[1055:]); err != nil {
					b.Fatal(err)
				}
				view := table.Snapshot()
				next := view.Checkpoint()
				proof, err := view.ProveConsistency(old)
				if errors.Is(err, memtable.ErrUnsupported) {
					b.Skip("consistency proofs unsupported")
				}
				if err != nil {
					b.Fatal(err)
				}
				if err := impl.Verifier.VerifyConsistency(old.RootDigest(), old, next.RootDigest(), next, proof); err != nil {
					b.Fatal(err)
				}
				b.Run("Generate", func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						if _, err := view.ProveConsistency(old); err != nil {
							b.Fatal(err)
						}
					}
				})
				b.Run("Verify", func(b *testing.B) {
					b.ReportAllocs()
					b.ReportMetric(float64(proof.PayloadBytes()), "witness-B")
					for i := 0; i < b.N; i++ {
						if err := impl.Verifier.VerifyConsistency(old.RootDigest(), old, next.RootDigest(), next, proof); err != nil {
							b.Fatal(err)
						}
					}
				})
			})
		}
	}
}
