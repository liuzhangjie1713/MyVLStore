package bmbtree_test

import (
	"fmt"
	"testing"

	bmb "VLStore/bmbtree"
)

func benchmarkRows(n int) []bmb.Record {
	rows := make([]bmb.Record, n)
	value := make([]byte, 128)
	for i := range rows {
		rows[i] = bmb.Record{Key: bmb.KeyFromUint64(uint64(i) * 2), Value: value}
	}
	return rows
}

// One Go op is one complete 32768-record component. Value hashing, memory
// ValueStore writes, allocation and index maintenance are all timed.
func BenchmarkAppend(b *testing.B) {
	const n = 32768
	rows := benchmarkRows(n)
	for _, algorithm := range []bmb.Algorithm{bmb.SHA256, bmb.BLAKE3} {
		for _, batch := range []int{1, 8, 32, 64, 256, 1024} {
			b.Run(fmt.Sprintf("hash%d/batch%d", algorithm, batch), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(n * 128)
				for i := 0; i < b.N; i++ {
					tree := newTree(b, algorithm, n, nil)
					for pos := 0; pos < n; pos += batch {
						appendRows(b, tree, rows[pos:pos+batch])
					}
				}
				b.ReportMetric(float64(n*b.N)/b.Elapsed().Seconds(), "records/s")
				b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(n*b.N), "ns/record")
			})
		}
	}
}

func BenchmarkVerifiedQuery(b *testing.B) {
	const n = 32768 + 13
	tree := newTree(b, bmb.SHA256, 32800, nil)
	rows := benchmarkRows(n)
	appendRows(b, tree, rows)
	v := tree.AcquireView()
	for _, query := range []struct {
		name   string
		lo, hi bmb.Key
	}{
		{"MainPoint", rows[5000].Key, rows[5000].Key},
		{"BufferPoint", rows[n-3].Key, rows[n-3].Key},
		{"Range128", rows[7000].Key, rows[7127].Key},
		{"CrossBoundary", rows[32760].Key, rows[n-1].Key},
		{"Missing", bmb.KeyFromUint64(999), bmb.KeyFromUint64(999)},
	} {
		b.Run(query.name, func(b *testing.B) {
			result, p, err := v.ProveRange(query.lo, query.hi)
			if err != nil {
				b.Fatal(err)
			}
			if err = bmb.VerifyRange(v.State(), query.lo, query.hi, result, p); err != nil {
				b.Fatal(err)
			}
			b.Run("Generate", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					if _, _, err := v.ProveRange(query.lo, query.hi); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("Verify", func(b *testing.B) {
				b.ReportAllocs()
				b.ReportMetric(float64(p.PayloadBytes()), "witness-B")
				for i := 0; i < b.N; i++ {
					if err := bmb.VerifyRange(v.State(), query.lo, query.hi, result, p); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}

func BenchmarkConsistency(b *testing.B) {
	rows := benchmarkRows(32800)
	tree := newTree(b, bmb.SHA256, 32800, nil)
	appendRows(b, tree, rows[:1055])
	old := tree.State()
	appendRows(b, tree, rows[1055:])
	v := tree.AcquireView()
	p, err := v.ProveConsistency(old)
	if err != nil {
		b.Fatal(err)
	}
	if err = bmb.VerifyConsistency(old, v.State(), p); err != nil {
		b.Fatal(err)
	}
	b.Run("Generate", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.ProveConsistency(old); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Verify", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(p.PayloadBytes()), "witness-B")
		for i := 0; i < b.N; i++ {
			if err := bmb.VerifyConsistency(old, v.State(), p); err != nil {
				b.Fatal(err)
			}
		}
	})
}
