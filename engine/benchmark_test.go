package engine

import (
	"context"
	"fmt"
	"testing"

	"VLStore/internal/testutil"
	"VLStore/model"
)

// Construction/ingestion/Flush are outside the query timer. Files are warm;
// this benchmark reports prototype call costs, not cold device performance.
func BenchmarkGlobalIndex(b *testing.B) {
	for _, a := range []model.Algorithm{model.SHA256, model.BLAKE3} {
		b.Run(fmt.Sprintf("hash%d", a), func(b *testing.B) {
			e := indexEngine(b, a)
			rows := testutil.OrderedRecords(96*64+18, 128)
			e.AppendBatch(rows[:70])
			old := e.State()
			if _, err := e.AppendBatch(rows[70:]); err != nil {
				b.Fatal(err)
			}
			if err := e.WaitFlush(context.Background()); err != nil {
				b.Fatal(err)
			}
			s := e.Snapshot()
			v := Verifier{}
			for _, query := range []struct {
				name   string
				lo, hi model.Key
			}{{"HistoricalPoint", rows[1500].Key, rows[1500].Key}, {"TailPoint", rows[len(rows)-3].Key, rows[len(rows)-3].Key}, {"Range1000", rows[200].Key, rows[1199].Key}, {"CrossBoundary", rows[572].Key, rows[580].Key}, {"ComponentGap", model.KeyFromUint64(191), model.KeyFromUint64(191)}} {
				b.Run(query.name, func(b *testing.B) {
					result, p, err := s.ProveRange(query.lo, query.hi)
					if err != nil {
						b.Fatal(err)
					}
					if err := v.VerifyRange(s.state.Root, s.State(), query.lo, query.hi, result, p); err != nil {
						b.Fatal(err)
					}
					b.Run("Generate", func(b *testing.B) {
						b.ReportAllocs()
						for i := 0; i < b.N; i++ {
							if _, _, err := s.ProveRange(query.lo, query.hi); err != nil {
								b.Fatal(err)
							}
						}
					})
					b.Run("Verify", func(b *testing.B) {
						b.ReportAllocs()
						b.ReportMetric(float64(p.PayloadBytes()), "witness-B")
						for i := 0; i < b.N; i++ {
							if err := v.VerifyRange(s.state.Root, s.State(), query.lo, query.hi, result, p); err != nil {
								b.Fatal(err)
							}
						}
					})
				})
			}
			p, err := s.ProveConsistency(old)
			if err != nil {
				b.Fatal(err)
			}
			if err := v.VerifyConsistency(old.Root, old, s.state.Root, s.State(), p); err != nil {
				b.Fatal(err)
			}
			b.Run("ConsistencyGenerate", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					if _, err := s.ProveConsistency(old); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("ConsistencyVerify", func(b *testing.B) {
				b.ReportAllocs()
				b.ReportMetric(float64(p.PayloadBytes()), "witness-B")
				for i := 0; i < b.N; i++ {
					if err := v.VerifyConsistency(old.Root, old, s.state.Root, s.State(), p); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
