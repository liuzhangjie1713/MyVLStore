package bmb

import "math/bits"

// compactSplit returns the largest power of two strictly smaller than count.
func compactSplit(count int) int { return 1 << (bits.Len(uint(count-1)) - 1) }

func leafNode(start, width int) int { return (Capacity + start) / width }

// rehashLeaf updates a leaf after writing slots [first, count). For a compact
// tail, only subtrees that became full are stored in the page; the folded
// root of a partial page is stored separately in State.BufferRoot.
func (p *Page) rehashLeaf(first int, compact bool, h hashing, st *Stats) Digest {
	count := p.count()
	for width := 2; width <= Capacity; width *= 2 {
		end := count / width
		if !compact {
			end = (count + width - 1) / width
		}
		base := Capacity / width
		for i := first / width; i < end; i++ {
			node := base + i
			p.setHash(node, h.pair(p.hash(2*node), p.hash(2*node+1)))
			st.MicroHashes++
		}
	}
	if !compact || count == Capacity {
		return p.hash(1)
	}
	st.MicroHashes += uint64(bits.OnesCount(uint(count)) - 1)
	return p.compactHash(0, count, h)
}

// compactHash reads a nonempty canonical subtree of the compact leaf. Its
// largest complete left block is aligned at start, as are all recursive blocks.
func (p *Page) compactHash(start, count int, h hashing) Digest {
	width := 1 << (bits.Len(uint(count)) - 1)
	left := p.hash(leafNode(start, width))
	if width == count {
		return left
	}
	return h.pair(left, p.compactHash(start+width, count-width, h))
}
