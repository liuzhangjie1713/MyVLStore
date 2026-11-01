package bmb

import "time"

// RangeProof is a page-micro-tree multiproof. Positions and the recursive
// shape are derived from the root-authenticated count. Outside hashes are depth-first;
// keys are needed only when an opened child's last record is not returned.
type RangeProof struct {
	Version uint8
	Start   uint64
	Before  *RecordHeader
	After   *RecordHeader
	Hashes  []Digest
	Keys    []Key
}

func (v *Reader) ProveRange(lo, hi Key) ([]Record, RangeProof, error) {
	return v.proveRange(lo, hi, nil)
}
func (v *Reader) ProveRangeWithStats(lo, hi Key) ([]Record, RangeProof, QueryStats, error) {
	var stats QueryStats
	rows, p, err := v.proveRange(lo, hi, &stats)
	return rows, p, stats, err
}
func (v *Reader) proveRange(lo, hi Key, stats *QueryStats) ([]Record, RangeProof, error) {
	var started time.Time
	if stats != nil {
		started = time.Now()
	}
	if lo.Compare(hi) > 0 {
		return nil, RangeProof{}, ErrInvalidRange
	}
	qread := v.session()
	a, b, err := qread.bounds(lo, hi)
	if err != nil {
		return nil, RangeProof{}, err
	}
	if stats != nil {
		stats.Locate = time.Since(started)
		started = time.Now()
	}
	proof := RangeProof{Version: 1, Start: a}
	left, right := a, b
	if a > 0 {
		e, err := qread.entryAt(a - 1)
		if err != nil {
			return nil, RangeProof{}, err
		}
		proof.Before = &RecordHeader{Key: e.Key, ValueHash: e.ValueHash}
		left--
	}
	if b < v.state.RecordCount {
		e, err := qread.entryAt(b)
		if err != nil {
			return nil, RangeProof{}, err
		}
		proof.After = &RecordHeader{Key: e.Key, ValueHash: e.ValueHash}
		right++
	}
	q := v.state.RecordCount / Capacity
	if left < q*Capacity && right > 0 {
		if err := qread.proveNode(rootLevel(q), 0, 0, q*Capacity, left, right, &proof); err != nil {
			return nil, RangeProof{}, err
		}
	}
	if v.buffer != nil && right > q*Capacity {
		if err := qread.proveNode(0, uint32(q), q*Capacity, v.state.RecordCount%Capacity, left, right, &proof); err != nil {
			return nil, RangeProof{}, err
		}
	}
	if stats != nil {
		stats.Proof = time.Since(started)
	}
	out, err := qread.recordsMeasured(a, b, stats)
	return out, proof, err
}
func (v *Reader) ProveGet(key Key) (Record, bool, RangeProof, error) {
	rows, p, err := v.ProveRange(key, key)
	if err != nil {
		return Record{}, false, p, err
	}
	if len(rows) == 0 {
		return Record{}, false, p, nil
	}
	return rows[0], true, p, nil
}
func (p RangeProof) PayloadBytes() int {
	n := 1 + 8 + 2 + len(p.Hashes)*32 + len(p.Keys)*16
	if p.Before != nil {
		n += 48
	}
	if p.After != nil {
		n += 48
	}
	return n // canonical fields, excluding transport framing/array lengths
}

func (v *readSession) proveNode(level int, id uint32, base, count, lo, hi uint64, out *RangeProof) error {
	if lo <= base && base+count <= hi {
		return nil
	}
	var p *Page
	if level == 0 && base == v.r.state.RecordCount/Capacity*Capacity && count < Capacity {
		p = v.r.buffer
	} else {
		var err error
		p, err = v.page(level, id)
		if err != nil {
			return err
		}
	}
	width := uint64(1)
	if level > 0 {
		width = recordWidth(level - 1)
	}
	first := int((max64(lo, base) - base) / width)
	last := int(pageCount(min64(hi, base+count)-base, width))
	if level > 0 {
		for i := first; i < last; i++ {
			childBase := base + uint64(i)*width
			childCount := min64(width, base+count-childBase)
			if childBase+childCount > hi {
				out.Keys = append(out.Keys, p.key(i))
			}
			if err := v.proveNode(level-1, id*Capacity+uint32(i), childBase, childCount, lo, hi, out); err != nil {
				return err
			}
		}
	}
	var visit func(int, int, int)
	visit = func(node, start, size int) {
		if start >= p.count() {
			return
		}
		if start+size <= first || start >= last {
			out.Hashes = append(out.Hashes, p.hash(node))
			return
		}
		if size == 1 {
			return
		}
		visit(node*2, start, size/2)
		visit(node*2+1, start+size/2, size/2)
	}
	visit(1, 0, Capacity)
	return nil
}

func max64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

type rangeVerifier struct {
	h          hashing
	empty      [6]Digest
	proof      RangeProof
	hashPos    int
	keyPos     int
	start, end uint64
	headers    []RecordHeader
}

func (r *rangeVerifier) node(level int, base, count uint64) (Digest, error) {
	width := uint64(1)
	if level > 0 {
		width = recordWidth(level - 1)
	}
	valid := int(pageCount(count, width))
	first := int((max64(r.start, base) - base) / width)
	last := int(pageCount(min64(r.end, base+count)-base, width))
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
	var visit func(int, int, int) (Digest, error)
	visit = func(start, size, height int) (Digest, error) {
		if start >= valid {
			return r.empty[height], nil
		}
		if start+size <= first || start >= last {
			if r.hashPos == len(r.proof.Hashes) {
				return Digest{}, badProof("missing sibling hash")
			}
			d := r.proof.Hashes[r.hashPos]
			r.hashPos++
			return d, nil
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
	if err := checkStateRoot(trustedRoot, state); err != nil {
		return err
	}
	if lo.Compare(hi) > 0 || proof.Version != 1 || proof.Start > state.RecordCount || uint64(len(rows)) > state.RecordCount-proof.Start {
		return ErrProof
	}
	a, b := proof.Start, proof.Start+uint64(len(rows))
	if (a > 0) != (proof.Before != nil) || (b < state.RecordCount) != (proof.After != nil) {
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
	for _, row := range rows {
		if row.Key.Compare(lo) < 0 || row.Key.Compare(hi) > 0 {
			return badProof("result is outside range")
		}
		headers = append(headers, RecordHeader{Key: row.Key, ValueHash: h.sum(row.Value)})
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
	r := rangeVerifier{h: h, empty: h.empty(), proof: proof, start: start, end: end, headers: headers}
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
		d, err := r.node(0, q*Capacity, state.RecordCount%Capacity)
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
	var rows []Record
	if found {
		rows = []Record{row}
	} else if row.Key != (Key{}) || len(row.Value) != 0 {
		return ErrProof
	}
	return VerifyRange(trustedRoot, state, key, key, rows, proof)
}
