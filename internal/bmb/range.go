package bmb

import (
	"math/bits"
	"slices"
	"time"
)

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

const PointInclusionProofVersion uint8 = 3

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
	qread := v.session()
	var lowerPath, upperPath pagePath
	a, b, err := qread.bounds(lo, hi, &lowerPath, &upperPath)
	if err != nil {
		return nil, RangeProof{}, err
	}
	if stats != nil {
		stats.Locate = time.Since(started)
		started = time.Now()
	}
	proof, err := qread.proveLocatedRange(a, b, &lowerPath, &upperPath)
	if err != nil {
		return nil, RangeProof{}, err
	}
	if stats != nil {
		stats.Proof = time.Since(started)
	}
	out, err := qread.recordsMeasured(a, b, stats)
	return out, proof, err
}

func (q *readSession) proveLocatedRange(a, b uint64, lowerPath, upperPath *pagePath) (RangeProof, error) {
	proof := RangeProof{Version: q.r.state.RangeProofVersion(), Start: a}
	left, right := a, b
	if a > 0 {
		e, err := q.entryAt(a - 1)
		if err != nil {
			return RangeProof{}, err
		}
		proof.Before = &RecordHeader{Key: e.Key, ValueHash: e.ValueHash}
		left--
	}
	if b < q.r.state.RecordCount {
		e, err := q.entryAt(b)
		if err != nil {
			return RangeProof{}, err
		}
		proof.After = &RecordHeader{Key: e.Key, ValueHash: e.ValueHash}
		right++
	}
	err := q.proveInterval(left, right, lowerPath, upperPath, &proof)
	return proof, err
}

func (q *readSession) proveInterval(left, right uint64, lowerPath, upperPath *pagePath, proof *RangeProof) error {
	v := q.r
	mainCount := v.state.RecordCount / Capacity * Capacity
	if left < mainCount && right > 0 {
		if err := q.proveMain(left, min64(right, mainCount), mainCount, lowerPath, upperPath, proof); err != nil {
			return err
		}
	}
	if v.buffer != nil && right > mainCount {
		if v.state.Version == CompactTailVersion {
			proof.Hashes = v.buffer.proveCompactTail(hashing{v.state.Algorithm}, mainCount, left, right, proof.Hashes)
		} else {
			first := int(max64(left, mainCount) - mainCount)
			proof.Hashes = v.buffer.appendOutsideHashes(first, int(right-mainCount), proof.Hashes)
		}
	}
	return nil
}
func (v *Reader) ProveGet(key Key) (Record, bool, RangeProof, error) {
	q := v.session()
	var path pagePath
	pos, err := q.lowerBound(key, false, &path)
	if err != nil {
		return Record{}, false, RangeProof{}, err
	}
	if pos < v.state.RecordCount {
		e, err := q.entryAt(pos)
		if err != nil {
			return Record{}, false, RangeProof{}, err
		}
		if e.Key == key {
			p := RangeProof{Version: PointInclusionProofVersion, Start: pos}
			if err := q.proveInterval(pos, pos+1, &path, &path, &p); err != nil {
				return Record{}, false, RangeProof{}, err
			}
			row, err := v.readRecord(e)
			return row, err == nil, p, err
		}
	}
	p, err := q.proveLocatedRange(pos, pos, &path, &path)
	return Record{}, false, p, err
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

// proveMain visits only the pages containing either edge of the opened interval.
// Page hashes follow child-before-parent order: the separate left branch comes
// first, then the right branch and the shared path. Keys use parent-first order.
func (q *readSession) proveMain(lo, hi, count uint64, lowerPath, upperPath *pagePath, out *RangeProof) error {
	if lo == 0 && hi == count {
		return nil
	}
	shared := 0
	for lo/recordWidth(shared) != (hi-1)/recordWidth(shared) {
		shared++
	}
	appendPage := func(level int, edge uint64) error {
		span := recordWidth(level)
		id := uint32(edge / span)
		base := uint64(id) * span
		end := min64(base+span, count)
		if lo <= base && end <= hi {
			return nil
		}
		// The predecessor may be in a page that neither key search visited.
		p := lowerPath[level]
		if p == nil || p.id() != id {
			p = upperPath[level]
		}
		if p == nil || p.id() != id {
			var err error
			p, err = q.page(level, id)
			if err != nil {
				return err
			}
		}
		width := childWidth(level)
		first := int((max64(lo, base) - base) / width)
		last := int(pageCount(min64(hi, end)-base, width))
		out.Hashes = p.appendOutsideHashes(first, last, out.Hashes)
		if hi < min64(base+uint64(last)*width, end) {
			out.Keys = append(out.Keys, p.key(last-1))
		}
		return nil
	}
	for level := 0; level < shared; level++ {
		if err := appendPage(level, lo); err != nil {
			return err
		}
	}
	for level := 0; level <= rootLevel(count/Capacity); level++ {
		if err := appendPage(level, hi-1); err != nil {
			return err
		}
	}
	slices.Reverse(out.Keys)
	return nil
}

// appendOutsideHashes emits the maximal aligned subtrees to either side of
// [first, end), in left-to-right order. A right sibling can include padding,
// but a subtree consisting only of padding is implicit in the proof.
func (p *Page) appendOutsideHashes(first, end int, hashes []Digest) []Digest {
	for start := 0; start < first; {
		width := 1 << (bits.Len(uint(first-start)) - 1)
		hashes = append(hashes, p.hash(leafNode(start, width)))
		start += width
	}
	for count := p.count(); end < count; {
		width := end & -end
		hashes = append(hashes, p.hash(leafNode(end, width)))
		end += width
	}
	return hashes
}

func max64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}
