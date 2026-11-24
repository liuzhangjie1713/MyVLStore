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

// RangeProofVersion returns the range proof format for a validated state.
func (s State) RangeProofVersion() uint8 {
	if s.Version == CompactTailVersion {
		return 2
	}
	return 1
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
	proof := RangeProof{Version: v.state.RangeProofVersion(), Start: a}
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
		if v.state.Version == CompactTailVersion {
			proof.Hashes = v.buffer.proveCompactTail(hashing{v.state.Algorithm}, q*Capacity, left, right, proof.Hashes)
		} else if err := qread.proveNode(0, uint32(q), q*Capacity, v.state.RecordCount%Capacity, left, right, &proof); err != nil {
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

func (p *Page) proveCompactTail(h hashing, base, lo, hi uint64, hashes []Digest) []Digest {
	var visit func(int, int)
	visit = func(start, count int) {
		a, b := base+uint64(start), base+uint64(start+count)
		if b <= lo || hi <= a {
			hashes = append(hashes, p.compactHash(start, count, h))
		} else if lo > a || b > hi {
			split := compactSplit(count)
			visit(start, split)
			visit(start+split, count-split)
		}
	}
	visit(0, p.count())
	return hashes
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
