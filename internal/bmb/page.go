package bmb

import (
	"encoding/binary"

	"VLStore/internal/digest"
)

// Page is the shared big-endian, pointer-free 4096-byte format.
// tree[1] is in the header; tree[2..63] occupy bytes [2112,4096).
type Page [PageBytes]byte
type hashing struct{ algorithm Algorithm }

func (h hashing) sum(b []byte) Digest { return digest.Sum(h.algorithm, b) }
func (h hashing) slot(k Key, d Digest) Digest {
	var b [48]byte
	copy(b[:16], k[:])
	copy(b[16:], d[:])
	return h.sum(b[:])
}
func (h hashing) pair(a, b Digest) Digest {
	var buf [64]byte
	copy(buf[:32], a[:])
	copy(buf[32:], b[:])
	return h.sum(buf[:])
}

const componentDomain = "VLStore/BMB/State"

// component commits the complete checkpoint descriptor, excluding Root itself.
// Encoding: domain[17], version[1], algorithm[1], four big-endian uint64s,
// three keys[16] and two digests[32], for a total of 163 bytes.
func (h hashing) component(s State) Digest {
	var b [len(componentDomain) + 2 + 4*8 + 3*16 + 2*32]byte
	off := copy(b[:], componentDomain)
	b[off], b[off+1] = s.Version, byte(s.Algorithm)
	off += 2
	for _, n := range [...]uint64{s.MaxRecords, s.ComponentID, s.StartSeq, s.RecordCount} {
		binary.BigEndian.PutUint64(b[off:off+8], n)
		off += 8
	}
	for _, key := range [...]Key{s.MinKey, s.MainMaxKey, s.MaxKey} {
		off += copy(b[off:], key[:])
	}
	off += copy(b[off:], s.MainRoot[:])
	copy(b[off:], s.BufferRoot[:])
	return h.sum(b[:])
}

var emptySHA = buildEmpty(SHA256)
var emptyBLAKE = buildEmpty(BLAKE3)

func buildEmpty(algorithm Algorithm) (e [6]Digest) {
	h := hashing{algorithm}
	for i := 1; i <= 5; i++ {
		e[i] = h.pair(e[i-1], e[i-1])
	}
	return
}
func (h hashing) empty() [6]Digest {
	if h.algorithm == BLAKE3 {
		return emptyBLAKE
	}
	return emptySHA
}
func newPage(level int, id uint32, h hashing) *Page {
	p := new(Page)
	initPage(p, level, id, h)
	return p
}

// initPage initializes an unused zeroed arena slot or a newly allocated page.
func initPage(p *Page, level int, id uint32, h hashing) {
	p[0] = 1
	if level > 0 {
		p[0] = 2
	}
	p[1] = byte(level)
	binary.BigEndian.PutUint32(p[4:8], id)
	e := h.empty()
	for base, height := 16, 1; base > 0; base, height = base/2, height+1 {
		for j := base; j < 2*base; j++ {
			p.setHash(j, e[height])
		}
	}
}
func (p *Page) count() int     { return int(binary.BigEndian.Uint16(p[2:4])) }
func (p *Page) setCount(n int) { binary.BigEndian.PutUint16(p[2:4], uint16(n)) }
func (p *Page) id() uint32     { return binary.BigEndian.Uint32(p[4:8]) }
func (p *Page) hash(i int) (d Digest) {
	off := 32
	if i > 1 {
		off = 2112 + (i-2)*32
	}
	copy(d[:], p[off:off+32])
	return
}
func (p *Page) setHash(i int, d Digest) {
	off := 32
	if i > 1 {
		off = 2112 + (i-2)*32
	}
	copy(p[off:off+32], d[:])
}
func (p *Page) key(i int) (k Key)       { copy(k[:], p[64+i*64:80+i*64]); return }
func (p *Page) digest(i int) (d Digest) { copy(d[:], p[80+i*64:112+i*64]); return }
func (p *Page) entry(i int) Entry {
	off := 64 + i*64
	return Entry{
		Key: p.key(i), ValueHash: p.digest(i),
		Ref: RecordRef{Offset: binary.BigEndian.Uint64(p[off+48 : off+56]), Size: binary.BigEndian.Uint64(p[off+56 : off+64])},
	}
}
func (p *Page) putLeaf(i int, e Entry, h hashing, st *Stats) {
	p.putLeafHashed(i, e, h.slot(e.Key, e.ValueHash), st)
}

func (p *Page) putLeafHashed(i int, e Entry, slot Digest, st *Stats) {
	p.putLeafSlot(i, e, slot)
	st.SlotHashes++
	p.setCount(i + 1)
	if i == 0 {
		copy(p[16:32], e.Key[:])
	}
}

func (p *Page) putLeafSlot(i int, e Entry, slot Digest) {
	off := 64 + i*64
	copy(p[off:off+16], e.Key[:])
	copy(p[off+16:off+48], e.ValueHash[:])
	binary.BigEndian.PutUint64(p[off+48:off+56], e.Ref.Offset)
	binary.BigEndian.PutUint64(p[off+56:off+64], e.Ref.Size)
	p.setHash(32+i, slot)
}

// fullLeafHashes holds the 31 interior nodes in page order, starting at root.
type fullLeafHashes [Capacity - 1]Digest

func (h hashing) buildLeafHashes(slots []Digest, hashes *fullLeafHashes, batchSHA256 bool) {
	if batchSHA256 {
		sha256LeafPairs(hashes[Capacity/2-1:], slots)
	} else {
		for i := 0; i < Capacity/2; i++ {
			hashes[Capacity/2+i-1] = h.pair(slots[2*i], slots[2*i+1])
		}
	}
	for node := Capacity/2 - 1; node > 0; node-- {
		hashes[node-1] = h.pair(hashes[2*node-1], hashes[2*node])
	}
}

// putFullLeaf initializes a fresh arena page whose slots are all occupied.
func (p *Page) putFullLeaf(id uint32, entries []Entry, slots []Digest, hashes *fullLeafHashes) {
	p[0] = 1
	p.setCount(Capacity)
	binary.BigEndian.PutUint32(p[4:8], id)
	copy(p[16:32], entries[0].Key[:])
	for i := range entries {
		p.putLeafSlot(i, entries[i], slots[i])
	}
	for i := range hashes {
		p.setHash(i+1, hashes[i])
	}
}

func (p *Page) putChild(i int, child *Page, count uint64, h hashing, st *Stats) {
	k, d := child.key(child.count()-1), child.hash(1)
	off := 64 + i*64
	copy(p[off:off+16], k[:])
	copy(p[off+16:off+48], d[:])
	binary.BigEndian.PutUint32(p[off+48:off+52], child.id())
	binary.BigEndian.PutUint64(p[off+56:off+64], count)
	p.setHash(32+i, h.slot(k, d))
	st.SlotHashes++
	if p.count() <= i {
		p.setCount(i + 1)
	}
	if i == 0 {
		copy(p[16:32], child[16:32])
	}
}

// Rehash the union of dirty paths once, after the batch has filled its slots.
func (p *Page) rehash(dirty uint32, h hashing, st *Stats) {
	for base := 32; base > 1; base /= 2 {
		var parents uint32
		for i := 0; i < base; i++ {
			if dirty&(uint32(1)<<i) != 0 {
				parents |= uint32(1) << uint(i/2)
			}
		}
		for i := 0; i < base/2; i++ {
			if parents&(uint32(1)<<i) != 0 {
				j := base/2 + i
				p.setHash(j, h.pair(p.hash(2*j), p.hash(2*j+1)))
				st.MicroHashes++
				if p[1] > 0 {
					st.MainMicroHashes++
				}
			}
		}
		dirty = parents
	}
}
