package bmb

import (
	"runtime"
	"sync"
)

const minParallelHashBytes = 64 << 10
const minHashBytesPerWorker = 32 << 10

// hashRecords partitions contiguous records by body bytes. Small batches stay
// on the caller; worker count is bounded by both work and scheduler capacity.
func hashRecords(rows []Record, entries []Entry, h hashing, limit int) {
	hashRecordsWithSlots(rows, entries, nil, h, limit, 0, nil)
}

func hashRecordsWithSlots(rows []Record, entries []Entry, slots []Digest, h hashing, limit, leafFirst int, leaves []fullLeafHashes) {
	leafEnd := leafFirst + len(leaves)*Capacity
	var total uint64
	for _, row := range rows {
		total += uint64(len(row.Value))
		if len(slots) != 0 {
			total += 64
		}
	}
	workers := min(limit, runtime.GOMAXPROCS(0), len(rows))
	if total < minParallelHashBytes {
		workers = 1
	} else {
		workers = max(1, min(workers, int(total/minHashBytesPerWorker)))
	}
	compute := func(first, end int) {
		for i := first; i < end; i++ {
			entries[i].ValueHash = h.sum(rows[i].Value)
			if len(slots) != 0 {
				slots[i] = h.slot(entries[i].Key, entries[i].ValueHash)
			}
		}
		for start := max(first, leafFirst); start+Capacity <= min(end, leafEnd); start += Capacity {
			h.buildLeafHashes(slots[start:start+Capacity], &leaves[(start-leafFirst)/Capacity])
		}
	}
	if workers <= 1 {
		compute(0, len(rows))
		return
	}
	var wg sync.WaitGroup
	first := 0
	var seen uint64
	for worker := 1; worker < workers; worker++ {
		end := first
		target := total * uint64(worker) / uint64(workers)
		for end < len(rows)-(workers-worker) && (end == first || seen < target) {
			seen += uint64(len(rows[end].Value))
			if len(slots) != 0 {
				seen += 64
			}
			end++
		}
		// Keep every prehashed leaf on one worker, even when body sizes vary.
		if end > leafFirst && end < leafEnd {
			boundary := leafFirst + (end-leafFirst+Capacity-1)/Capacity*Capacity
			for ; end < boundary; end++ {
				seen += uint64(len(rows[end].Value)) + 64
			}
		}
		if end == first || end == len(rows) {
			break
		}
		wg.Add(1)
		go func(first, end int) {
			defer wg.Done()
			compute(first, end)
		}(first, end)
		first = end
	}
	compute(first, len(rows))
	wg.Wait()
}
