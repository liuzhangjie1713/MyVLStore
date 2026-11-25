package bmb

import (
	"runtime"
	"sync"
)

type rangeVerifier struct {
	h           hashing
	empty       [6]Digest
	proof       RangeProof
	hashPos     int
	keyPos      int
	start, end  uint64
	headers     []RecordHeader
	firstLeaf   uint64
	leafRoots   []Digest
	batchSHA256 bool
}

// fullLeafRoot folds all 32 occupied slots in the same order as the proof tree.
func fullLeafRoot(h hashing, slots *[Capacity]Digest) Digest {
	for width := Capacity; width > 1; width /= 2 {
		for i := 0; i < width/2; i++ {
			slots[i] = h.pair(slots[2*i], slots[2*i+1])
		}
	}
	return slots[0]
}

func batchSHA256LeafRoot(h hashing, headers []RecordHeader) Digest {
	var slots [Capacity]Digest
	sha256SlotHashes(slots[:], headers)
	sha256LeafPairs(slots[:Capacity/2], slots[:])
	for width := Capacity / 2; width > 1; width /= 2 {
		for i := 0; i < width/2; i++ {
			slots[i] = h.pair(slots[2*i], slots[2*i+1])
		}
	}
	return slots[0]
}

const minParallelRangeRows = 1024

// Limit extra goroutines across concurrent verifications. If the budget is in
// use, the caller continues with fewer workers or verifies serially.
var rangeWorkerSlots = make(chan struct{}, 3)

func takeRangeWorkers(rows int) int {
	if rows < minParallelRangeRows {
		return 0
	}
	for n, limit := 0, min(cap(rangeWorkerSlots), runtime.GOMAXPROCS(0)-1); ; n++ {
		if n == limit {
			return n
		}
		select {
		case rangeWorkerSlots <- struct{}{}:
		default:
			return n
		}
	}
}

func (r *rangeVerifier) prepareLeafRoots(rows []Record, first uint64, workers int) {
	head := (Capacity - int(first%Capacity)) % Capacity
	leaves := (len(rows) - head) / Capacity
	tail := head + leaves*Capacity
	headers := r.headers[first-r.start:]
	r.firstLeaf = (first + uint64(head)) / Capacity
	r.leafRoots = make([]Digest, leaves)

	// Partial pages still need the proof traversal and boundary witnesses.
	for i := 0; i < head; i++ {
		headers[i].ValueHash = r.h.sum(rows[i].Value)
	}
	for i := tail; i < len(rows); i++ {
		headers[i].ValueHash = r.h.sum(rows[i].Value)
	}

	// Capture only the hashing configuration and output slice. The verifier's
	// proof cursor stays on the caller's stack, including for serial queries.
	h, roots := r.h, r.leafRoots
	compute := func(from, to int) {
		var slots [Capacity]Digest
		for leaf := from; leaf < to; leaf++ {
			base := head + leaf*Capacity
			for i, row := range rows[base : base+Capacity] {
				slots[i] = h.slot(row.Key, h.sum(row.Value))
			}
			roots[leaf] = fullLeafRoot(h, &slots)
		}
	}
	if r.batchSHA256 {
		compute = func(from, to int) {
			var headers [Capacity]RecordHeader
			for leaf := from; leaf < to; leaf++ {
				base := head + leaf*Capacity
				for i, row := range rows[base : base+Capacity] {
					headers[i] = RecordHeader{Key: row.Key, ValueHash: h.sum(row.Value)}
				}
				roots[leaf] = batchSHA256LeafRoot(h, headers[:])
			}
		}
	}
	var wg sync.WaitGroup
	for worker := 1; worker < workers; worker++ {
		wg.Add(1)
		go func(from, to int) {
			defer wg.Done()
			compute(from, to)
		}(leaves*worker/workers, leaves*(worker+1)/workers)
	}
	compute(0, leaves/workers)
	wg.Wait()
}

func (r *rangeVerifier) sibling() (Digest, error) {
	if r.hashPos == len(r.proof.Hashes) {
		return Digest{}, badProof("missing sibling hash")
	}
	d := r.proof.Hashes[r.hashPos]
	r.hashPos++
	return d, nil
}

func (r *rangeVerifier) compactTail(base uint64, count int) (Digest, error) {
	if base+uint64(count) <= r.start || r.end <= base {
		return r.sibling()
	}
	if count == 1 {
		head := r.headers[base-r.start]
		return r.h.slot(head.Key, head.ValueHash), nil
	}
	split := compactSplit(count)
	left, err := r.compactTail(base, split)
	if err != nil {
		return Digest{}, err
	}
	right, err := r.compactTail(base+uint64(split), count-split)
	if err != nil {
		return Digest{}, err
	}
	return r.h.pair(left, right), nil
}

func (r *rangeVerifier) node(level int, base, count uint64) (Digest, error) {
	if level == 0 && len(r.leafRoots) != 0 {
		leaf := base / Capacity
		if leaf >= r.firstLeaf && leaf-r.firstLeaf < uint64(len(r.leafRoots)) {
			return r.leafRoots[leaf-r.firstLeaf], nil
		}
	}
	width := uint64(1)
	if level > 0 {
		width = recordWidth(level - 1)
	}
	valid := int(pageCount(count, width))
	first := int((max64(r.start, base) - base) / width)
	last := int(pageCount(min64(r.end, base+count)-base, width))
	if level == 0 && first == 0 && last == Capacity && r.batchSHA256 {
		start := base - r.start
		return batchSHA256LeafRoot(r.h, r.headers[start:start+Capacity]), nil
	}
	var slots [Capacity]Digest
	for i := first; i < last; i++ {
		if level == 0 {
			head := r.headers[base+uint64(i)-r.start]
			slots[i] = r.h.slot(head.Key, head.ValueHash)
		} else {
			childBase := base + uint64(i)*width
			childCount := min64(width, base+count-childBase)
			var key Key
			if childBase+childCount > r.end {
				if r.keyPos == len(r.proof.Keys) {
					return Digest{}, badProof("missing child maximum")
				}
				key = r.proof.Keys[r.keyPos]
				r.keyPos++
			} else {
				key = r.headers[childBase+childCount-1-r.start].Key
			}
			d, err := r.node(level-1, childBase, childCount)
			if err != nil {
				return Digest{}, err
			}
			slots[i] = r.h.slot(key, d)
		}
	}
	if level == 0 && first == 0 && last == Capacity {
		return fullLeafRoot(r.h, &slots), nil
	}
	var visit func(int, int, int) (Digest, error)
	visit = func(start, size, height int) (Digest, error) {
		if start >= valid {
			return r.empty[height], nil
		}
		if start+size <= first || start >= last {
			return r.sibling()
		}
		if size == 1 {
			return slots[start], nil
		}
		a, err := visit(start, size/2, height-1)
		if err != nil {
			return Digest{}, err
		}
		b, err := visit(start+size/2, size/2, height-1)
		if err != nil {
			return Digest{}, err
		}
		return r.h.pair(a, b), nil
	}
	return visit(0, Capacity, 5)
}

// VerifyRange authenticates state against trustedRoot, then verifies the actual
// query, returned values and proof without server pages or the ValueStore.
// trustedRoot must come from the caller's accepted checkpoint or external anchor.
func VerifyRange(trustedRoot Digest, state State, lo, hi Key, rows []Record, proof RangeProof) error {
	if proof.Version != state.RangeProofVersion() {
		return ErrProof
	}
	return verifyInterval(trustedRoot, state, lo, hi, rows, proof, true)
}

func verifyInterval(trustedRoot Digest, state State, lo, hi Key, rows []Record, proof RangeProof, requireNeighbors bool) error {
	if err := checkStateRoot(trustedRoot, state); err != nil {
		return err
	}
	if lo.Compare(hi) > 0 || proof.Start > state.RecordCount || uint64(len(rows)) > state.RecordCount-proof.Start {
		return ErrProof
	}
	a, b := proof.Start, proof.Start+uint64(len(rows))
	if requireNeighbors && ((a > 0) != (proof.Before != nil) || (b < state.RecordCount) != (proof.After != nil)) {
		return badProof("missing or extraneous boundary")
	}
	h := hashing{state.Algorithm}
	headers := make([]RecordHeader, 0, len(rows)+2)
	start, end := a, b
	if proof.Before != nil {
		if proof.Before.Key.Compare(lo) >= 0 {
			return badProof("predecessor is inside range")
		}
		headers = append(headers, *proof.Before)
		start--
	}
	extraWorkers := takeRangeWorkers(len(rows))
	if extraWorkers > 0 {
		defer func() {
			for i := 0; i < extraWorkers; i++ {
				<-rangeWorkerSlots
			}
		}()
	}
	for _, row := range rows {
		if row.Key.Compare(lo) < 0 || row.Key.Compare(hi) > 0 {
			return badProof("result is outside range")
		}
		header := RecordHeader{Key: row.Key}
		if extraWorkers == 0 {
			header.ValueHash = h.sum(row.Value)
		}
		headers = append(headers, header)
	}
	if proof.After != nil {
		if proof.After.Key.Compare(hi) <= 0 {
			return badProof("successor is inside range")
		}
		headers = append(headers, *proof.After)
		end++
	}
	for i := 1; i < len(headers); i++ {
		if headers[i-1].Key.Compare(headers[i].Key) >= 0 {
			return badProof("unordered records")
		}
	}
	q := state.RecordCount / Capacity
	for i, head := range headers {
		pos := start + uint64(i)
		if pos == 0 && head.Key != state.MinKey || pos+1 == state.RecordCount && head.Key != state.MaxKey || q > 0 && pos+1 == q*Capacity && head.Key != state.MainMaxKey {
			return badProof("checkpoint boundary mismatch")
		}
	}
	r := rangeVerifier{h: h, empty: h.empty(), proof: proof, start: start, end: end, headers: headers,
		batchSHA256: batchSHA256ForRows(state.Algorithm, rows)}
	if extraWorkers > 0 {
		r.prepareLeafRoots(rows, a, extraWorkers+1)
	}
	if start < q*Capacity && end > 0 {
		d, err := r.node(rootLevel(q), 0, q*Capacity)
		if err != nil {
			return err
		}
		if d != state.MainRoot {
			return badProof("Main root mismatch")
		}
	}
	if state.RecordCount%Capacity > 0 && end > q*Capacity {
		var d Digest
		var err error
		if state.Version == CompactTailVersion {
			d, err = r.compactTail(q*Capacity, int(state.RecordCount%Capacity))
		} else {
			d, err = r.node(0, q*Capacity, state.RecordCount%Capacity)
		}
		if err != nil {
			return err
		}
		if d != state.BufferRoot {
			return badProof("Buffer root mismatch")
		}
	}
	if r.hashPos != len(proof.Hashes) || r.keyPos != len(proof.Keys) {
		return badProof("unused proof material")
	}
	return nil
}

// VerifyGet verifies a point result against an independently trusted root.
func VerifyGet(trustedRoot Digest, state State, key Key, row Record, found bool, proof RangeProof) error {
	if proof.Version == PointInclusionProofVersion {
		if !found || row.Key != key || proof.Before != nil || proof.After != nil {
			return badProof("invalid point inclusion")
		}
		return verifyInterval(trustedRoot, state, key, key, []Record{row}, proof, false)
	}
	var rows []Record
	if found {
		rows = []Record{row}
	} else if row.Key != (Key{}) || len(row.Value) != 0 {
		return ErrProof
	}
	return VerifyRange(trustedRoot, state, key, key, rows, proof)
}
