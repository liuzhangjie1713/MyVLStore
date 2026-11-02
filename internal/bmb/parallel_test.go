package bmb

import (
	"crypto/sha256"
	"testing"
)

func TestParallelHashUnevenBodies(t *testing.T) {
	for _, lengths := range [][]int{{0}, {1, 0, 7}, {1 << 20, 0, 1, 2, 8192}, {32768, 1, 65536, 4096, 0, 131072}} {
		rows := make([]Record, len(lengths))
		for i, n := range lengths {
			rows[i].Value = make([]byte, n)
			for j := range rows[i].Value {
				rows[i].Value[j] = byte(i + j)
			}
		}
		for _, workers := range []int{1, 2, 4, 128} {
			entries := make([]Entry, len(rows))
			hashRecords(rows, entries, hashing{SHA256}, workers)
			for i := range rows {
				if entries[i].ValueHash != Digest(sha256.Sum256(rows[i].Value)) {
					t.Fatalf("workers=%d lengths=%v record=%d", workers, lengths, i)
				}
			}
		}
	}
}
