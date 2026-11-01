package disktable_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"VLStore/disktable"
	bmb "VLStore/memtable/bmbtree"
	"VLStore/model"
)

// Inputs, paired value writes and index flush are outside query timers. ReadAt
// counters count calls and returned bytes, not actual device I/O or cold misses.
func BenchmarkDiskQuery(b *testing.B) {
	for _, a := range []model.Algorithm{model.SHA256, model.BLAKE3} {
		for _, policy := range []disktable.InternalCache{disktable.CacheTop, disktable.CacheAll, disktable.CacheNone} {
			for _, single := range []bool{false, true} {
				b.Run(fmt.Sprintf("hash%d/cache%d/single%t", a, policy, single), func(b *testing.B) {
					memory, _, values, path, rows := diskFixture(b, 16384, 1024, a)
					table, err := disktable.FlushBMB(context.Background(), path, memory, values, disktable.FlushOptions{NoSync: true, ReadOptions: disktable.BMBOptions{InternalCache: policy, PerRecordValues: single}})
					if err != nil {
						b.Fatal(err)
					}
					defer table.Close()
					for _, query := range []struct {
						name   string
						lo, hi model.Key
					}{{"Point", rows[5000].Key, rows[5000].Key}, {"Range10000", rows[17].Key, rows[10016].Key}} {
						b.Run(query.name, func(b *testing.B) {
							result, proof, err := table.ProveRange(query.lo, query.hi)
							if err != nil {
								b.Fatal(err)
							}
							state := table.State()
							if err := bmb.VerifyRange(state.Root, state, query.lo, query.hi, result, proof); err != nil {
								b.Fatal(err)
							}
							b.Run("Generate", func(b *testing.B) {
								b.ReportAllocs()
								ix, vs := table.IOStats(), values.IOStats()
								b.ResetTimer()
								for i := 0; i < b.N; i++ {
									if _, _, err := table.ProveRange(query.lo, query.hi); err != nil {
										b.Fatal(err)
									}
								}
								b.StopTimer()
								b.ReportMetric(float64(table.IOStats().ReadCalls-ix.ReadCalls)/float64(b.N), "index-reads/op")
								b.ReportMetric(float64(values.IOStats().ReadCalls-vs.ReadCalls)/float64(b.N), "value-reads/op")
								b.ReportMetric(float64(values.IOStats().ReadBytes-vs.ReadBytes)/float64(b.N), "value-B/op")
							})
							b.Run("Breakdown", func(b *testing.B) {
								var sum bmb.QueryStats
								for i := 0; i < b.N; i++ {
									_, _, stats, err := table.ProveRangeWithStats(query.lo, query.hi)
									if err != nil {
										b.Fatal(err)
									}
									sum.Locate += stats.Locate
									sum.IndexScan += stats.IndexScan
									sum.ValueRead += stats.ValueRead
									sum.Proof += stats.Proof
								}
								b.ReportMetric(float64(sum.Locate.Nanoseconds())/float64(b.N), "locate-ns/op")
								b.ReportMetric(float64(sum.IndexScan.Nanoseconds())/float64(b.N), "scan-ns/op")
								b.ReportMetric(float64(sum.ValueRead.Nanoseconds())/float64(b.N), "values-ns/op")
								b.ReportMetric(float64(sum.Proof.Nanoseconds())/float64(b.N), "proof-ns/op")
							})
							b.Run("Verify", func(b *testing.B) {
								b.ReportAllocs()
								b.ReportMetric(float64(proof.PayloadBytes()), "witness-B")
								for i := 0; i < b.N; i++ {
									if err := bmb.VerifyRange(state.Root, state, query.lo, query.hi, result, proof); err != nil {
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
}

// Each measured Flush starts with a newly written paired body file. Component
// construction/ingestion and cleanup are outside the timer; dirty-body Sync,
// index export, directory publication and opening the disk reader are inside.
func BenchmarkFlush(b *testing.B) {
	for _, noSync := range []bool{false, true} {
		b.Run(fmt.Sprintf("noSync%t", noSync), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				memory, _, values, path, _ := diskFixture(b, 32768, 1024, model.SHA256)
				b.StartTimer()
				table, err := disktable.FlushBMB(context.Background(), path, memory, values, disktable.FlushOptions{NoSync: noSync})
				if err != nil {
					b.Fatal(err)
				}
				if err := table.Close(); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				if err := values.Close(); err != nil {
					b.Fatal(err)
				}
				for _, file := range []string{path, valuesPath(path)} {
					if err := os.Remove(file); err != nil {
						b.Fatal(err)
					}
				}
				b.StartTimer()
			}
		})
	}
}
