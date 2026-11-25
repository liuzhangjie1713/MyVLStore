package bmb

import (
	"runtime"
	"sync"
)

const minParallelFullLeaves = 8

// appendPreparedLeaves changes only slots outside every old view's main prefix.
// A partial old buffer remains private; newly complete leaves are independent
// zeroed arena pages. No published page or right-spine page is reused.
func (next *View) appendPreparedLeaves(old *View, prepared *PreparedBatch, h hashing) uint64 {
	entries, slots := prepared.entries, prepared.slots
	next.state.RecordCount += uint64(len(entries))
	q := old.state.RecordCount / Capacity
	pos := 0
	compact := next.state.Version == CompactTailVersion
	if old.buffer != nil {
		buffer := new(Page)
		*buffer = *old.buffer
		next.stats.OldPagesCopied++
		first := buffer.count()
		for pos < len(entries) && buffer.count() < Capacity {
			i := buffer.count()
			buffer.putLeafHashed(i, entries[pos], slots[pos], &next.stats)
			pos++
		}
		root := buffer.rehashLeaf(first, compact, h, &next.stats)
		if buffer.count() != Capacity {
			next.buffer, next.state.BufferRoot = buffer, root
			return q
		}
		next.arenas[0][q] = *buffer
		next.stats.NewLeafPages++
		q++
	}
	full := (len(entries) - pos) / Capacity
	build := func(first, end int, stats *Stats) {
		var hashes fullLeafHashes
		for leaf := first; leaf < end; leaf++ {
			p := &next.arenas[0][q+uint64(leaf)]
			start := pos + leaf*Capacity
			end := start + Capacity
			leafSlots := slots[start:end]
			if leaf < len(prepared.leafHashes) {
				p.putFullLeaf(uint32(q)+uint32(leaf), entries[start:end], leafSlots, &prepared.leafHashes[leaf])
			} else {
				h.buildLeafHashes(leafSlots, &hashes, prepared.batchSHA256)
				p.putFullLeaf(uint32(q)+uint32(leaf), entries[start:end], leafSlots, &hashes)
			}
		}
		stats.SlotHashes += uint64(end-first) * Capacity
		stats.MicroHashes += uint64(end-first) * (Capacity - 1)
		stats.NewLeafPages += uint64(end - first)
	}
	workers := min(prepared.authWorkers, runtime.GOMAXPROCS(0), full)
	// A handful of pages is cheaper to build on the caller than to schedule.
	if full < minParallelFullLeaves {
		workers = 1
	}
	if workers <= 1 {
		build(0, full, &next.stats)
	} else {
		stats := make([]Stats, workers)
		var wg sync.WaitGroup
		for worker := 0; worker < workers-1; worker++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				build(full*worker/workers, full*(worker+1)/workers, &stats[worker])
			}(worker)
		}
		build(full*(workers-1)/workers, full, &stats[workers-1])
		wg.Wait()
		for _, st := range stats {
			next.stats.SlotHashes += st.SlotHashes
			next.stats.MicroHashes += st.MicroHashes
			next.stats.NewLeafPages += st.NewLeafPages
		}
	}
	q += uint64(full)
	pos += full * Capacity
	if pos == len(entries) {
		next.state.BufferRoot = h.empty()[5]
		return q
	}
	buffer := newPage(0, uint32(q), h)
	for pos < len(entries) {
		i := buffer.count()
		buffer.putLeafHashed(i, entries[pos], slots[pos], &next.stats)
		pos++
	}
	next.buffer, next.state.BufferRoot = buffer, buffer.rehashLeaf(0, compact, h, &next.stats)
	return q
}
