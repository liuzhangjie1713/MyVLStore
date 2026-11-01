// Package mmr implements VLStore's ordinary post-order Merkle mountain range.
// Nodes are append-only; views share immutable prefixes and immutable peak lists.
package mmr

import (
	"encoding/binary"
	"math/bits"

	"VLStore/index"
	"VLStore/internal/digest"
	"VLStore/model"
)

const domain = "VLStore/MMR/v1"
const maxLeaves = uint64(1<<63 - 1)

var ErrProof = index.ErrProof

type Block struct {
	First  uint64
	Height uint8
}
type peak struct {
	Block
	hash model.Digest
}
type Stats struct{ LeafHashes, ParentHashes, RootHashes uint64 }
type Tree struct{ view View }
type View struct {
	algorithm model.Algorithm
	count     uint64
	nodes     []model.Digest
	peaks     []peak
	root      model.Digest
	stats     Stats
}

func ValidAlgorithm(a model.Algorithm) bool           { return digest.Valid(a) }
func sum(a model.Algorithm, data []byte) model.Digest { return digest.Sum(a, data) }

// Hash is used only after validating the selected algorithm.
func Hash(a model.Algorithm, data []byte) model.Digest { return sum(a, data) }
func Leaf(a model.Algorithm, payload []byte) model.Digest {
	b := make([]byte, 0, len(domain)+1+len(payload))
	b = append(b, domain...)
	b = append(b, 0)
	b = append(b, payload...)
	return sum(a, b)
}
func parent(a model.Algorithm, b Block, l, r model.Digest) model.Digest {
	var data [88]byte
	copy(data[:14], domain)
	data[14] = 1
	binary.BigEndian.PutUint64(data[15:23], b.First)
	data[23] = b.Height
	copy(data[24:56], l[:])
	copy(data[56:], r[:])
	return sum(a, data[:])
}

// Cover gives the maximal aligned power-of-two blocks covering [first,end).
func Cover(first, end uint64) ([]Block, error) {
	if first > end || end > maxLeaves {
		return nil, ErrProof
	}
	var blocks []Block
	for first < end {
		height := bits.Len64(end-first) - 1
		if first != 0 {
			if align := bits.TrailingZeros64(first); align < height {
				height = align
			}
		}
		blocks = append(blocks, Block{first, uint8(height)})
		first += uint64(1) << height
	}
	return blocks, nil
}
func Root(a model.Algorithm, count uint64, hashes []model.Digest) (model.Digest, error) {
	if !ValidAlgorithm(a) || count > maxLeaves || len(hashes) != bits.OnesCount64(count) {
		return model.Digest{}, ErrProof
	}
	data := make([]byte, 23, 23+len(hashes)*32)
	copy(data[:14], domain)
	data[14] = 2
	binary.BigEndian.PutUint64(data[15:23], count)
	for _, h := range hashes {
		data = append(data, h[:]...)
	}
	return sum(a, data), nil
}
func NewTree(a model.Algorithm) (*Tree, error) {
	root, err := Root(a, 0, nil)
	if err != nil {
		return nil, err
	}
	return &Tree{view: View{algorithm: a, root: root, stats: Stats{RootHashes: 1}}}, nil
}
func (t *Tree) View() View        { return t.view }
func (v View) Count() uint64      { return v.count }
func (v View) Root() model.Digest { return v.root }
func (v View) Stats() Stats       { return v.stats }
func (v View) Peaks() []model.Digest {
	out := make([]model.Digest, len(v.peaks))
	for i, p := range v.peaks {
		out[i] = p.hash
	}
	return out
}
func (v View) node(b Block) model.Digest {
	last := b.First + (uint64(1) << b.Height) - 1
	return v.nodes[2*last-uint64(bits.OnesCount64(last))+uint64(b.Height)]
}
func (t *Tree) Append(leaf model.Digest) error {
	old := t.view
	if old.count >= maxLeaves {
		return ErrProof
	}
	next := old
	next.peaks = append([]peak(nil), old.peaks...)
	next.nodes = append(next.nodes, leaf)
	next.peaks = append(next.peaks, peak{Block{old.count, 0}, leaf})
	next.stats.LeafHashes++
	for len(next.peaks) > 1 {
		n := len(next.peaks)
		l, r := next.peaks[n-2], next.peaks[n-1]
		if l.Height != r.Height {
			break
		}
		b := Block{l.First, l.Height + 1}
		h := parent(next.algorithm, b, l.hash, r.hash)
		next.nodes = append(next.nodes, h)
		next.peaks = append(next.peaks[:n-2], peak{b, h})
		next.stats.ParentHashes++
	}
	next.count++
	next.root, _ = Root(next.algorithm, next.count, next.Peaks())
	next.stats.RootHashes++
	t.view = next
	return nil
}
func (v View) BlockHashes(first, end uint64) ([]model.Digest, error) {
	if end > v.count {
		return nil, ErrProof
	}
	blocks, err := Cover(first, end)
	if err != nil {
		return nil, err
	}
	var hashes []model.Digest
	for _, b := range blocks {
		hashes = append(hashes, v.node(b))
	}
	return hashes, nil
}
func (v View) ProveRange(first, end uint64) ([]model.Digest, error) {
	var hashes []model.Digest
	err := v.rangeHashes(first, end, func(d model.Digest) { hashes = append(hashes, d) })
	return hashes, err
}

// rangeHashes emits in canonical order, allowing proof encoders to write their
// own payload directly without an intermediate digest slice.
func (v View) rangeHashes(first, end uint64, emit func(model.Digest)) error {
	if first > end || end > v.count {
		return ErrProof
	}
	var visit func(Block)
	visit = func(b Block) {
		if b.First+(uint64(1)<<b.Height) <= first || b.First >= end {
			emit(v.node(b))
			return
		}
		if b.Height == 0 {
			return
		}
		visit(Block{b.First, b.Height - 1})
		visit(Block{b.First + (uint64(1) << (b.Height - 1)), b.Height - 1})
	}
	for _, p := range v.peaks {
		visit(p.Block)
	}
	return nil
}
func VerifyRange(a model.Algorithm, count, first, end uint64, leaves, hashes []model.Digest, expected model.Digest) error {
	return verifyRange(a, count, first, end, len(leaves), len(hashes),
		func(i int) model.Digest { return leaves[i] },
		func(i int) model.Digest { return hashes[i] }, expected)
}

func verifyRange(a model.Algorithm, count, first, end uint64, leafCount, hashCount int,
	leafAt, hashAt func(int) model.Digest, expected model.Digest) error {
	if !ValidAlgorithm(a) || first > end || end > count || count > maxLeaves || uint64(leafCount) != end-first {
		return ErrProof
	}
	blocks, _ := Cover(0, count)
	hp, lp := 0, 0
	var visit func(Block) (model.Digest, error)
	visit = func(b Block) (model.Digest, error) {
		if b.First+(uint64(1)<<b.Height) <= first || b.First >= end {
			if hp == hashCount {
				return model.Digest{}, ErrProof
			}
			h := hashAt(hp)
			hp++
			return h, nil
		}
		if b.Height == 0 {
			if lp == leafCount {
				return model.Digest{}, ErrProof
			}
			h := leafAt(lp)
			lp++
			return h, nil
		}
		l, err := visit(Block{b.First, b.Height - 1})
		if err != nil {
			return model.Digest{}, err
		}
		r, err := visit(Block{b.First + (uint64(1) << (b.Height - 1)), b.Height - 1})
		if err != nil {
			return model.Digest{}, err
		}
		return parent(a, b, l, r), nil
	}
	var peaks []model.Digest
	for _, b := range blocks {
		h, err := visit(b)
		if err != nil {
			return err
		}
		peaks = append(peaks, h)
	}
	root, _ := Root(a, count, peaks)
	if hp != hashCount || lp != leafCount || root != expected {
		return ErrProof
	}
	return nil
}

// Extend authenticates the old frontier and explicitly appends the bridge leaf,
// followed by the canonical blocks [oldCount+1,newCount). No bridge can be hidden
// inside an opaque new subtree and disconnected from the component proof.
func Extend(a model.Algorithm, oldCount, newCount uint64, oldPeaks []model.Digest, oldRoot, bridge model.Digest, suffix []model.Digest, newRoot model.Digest) error {
	if oldCount >= newCount || newCount > maxLeaves {
		return ErrProof
	}
	root, err := Root(a, oldCount, oldPeaks)
	if err != nil || root != oldRoot {
		return ErrProof
	}
	blocks, _ := Cover(0, oldCount)
	stack := make([]peak, len(blocks))
	for i, b := range blocks {
		stack[i] = peak{b, oldPeaks[i]}
	}
	appendBlock := func(b Block, h model.Digest) {
		stack = append(stack, peak{b, h})
		for len(stack) > 1 {
			n := len(stack)
			l, r := stack[n-2], stack[n-1]
			if l.Height != r.Height {
				break
			}
			p := Block{l.First, l.Height + 1}
			stack = append(stack[:n-2], peak{p, parent(a, p, l.hash, r.hash)})
		}
	}
	appendBlock(Block{oldCount, 0}, bridge)
	blocks, _ = Cover(oldCount+1, newCount)
	if len(blocks) != len(suffix) {
		return ErrProof
	}
	for i, b := range blocks {
		appendBlock(b, suffix[i])
	}
	want, _ := Cover(0, newCount)
	if len(want) != len(stack) {
		return ErrProof
	}
	peaks := make([]model.Digest, len(stack))
	for i, p := range stack {
		if p.Block != want[i] {
			return ErrProof
		}
		peaks[i] = p.hash
	}
	root, _ = Root(a, newCount, peaks)
	if root != newRoot {
		return ErrProof
	}
	return nil
}
