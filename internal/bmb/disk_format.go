package bmb

import (
	"encoding/binary"
	"errors"
	"fmt"
)

var ErrIndex = errors.New("invalid BMB index")

// ParseFooter validates the BMBPG003 format, including all offsets and
// page counts against the shape implied by the metadata-bound frozen State.
// It does not establish trust in a server-supplied root.
func ParseFooter(footer []byte, fileBytes int64) (State, []LevelLayout, error) {
	bad := func() (State, []LevelLayout, error) { return State{}, nil, ErrIndex }
	if len(footer) != PageBytes || fileBytes < 2*PageBytes || fileBytes%PageBytes != 0 || string(footer[:8]) != "BMBPG003" {
		return bad()
	}
	s := State{Version: footer[10], Algorithm: Algorithm(footer[8]), ComponentID: binary.BigEndian.Uint64(footer[16:24]), StartSeq: binary.BigEndian.Uint64(footer[24:32]), RecordCount: binary.BigEndian.Uint64(footer[32:40]), MaxRecords: binary.BigEndian.Uint64(footer[184:192])}
	copy(s.MinKey[:], footer[40:56])
	copy(s.MainMaxKey[:], footer[56:72])
	copy(s.MaxKey[:], footer[72:88])
	copy(s.MainRoot[:], footer[88:120])
	copy(s.BufferRoot[:], footer[120:152])
	copy(s.Root[:], footer[152:184])
	if err := checkState(s); err != nil {
		return bad()
	}
	if s.RecordCount != s.MaxRecords {
		return bad()
	}
	q := s.RecordCount / Capacity
	levels := make([]LevelLayout, rootLevel(q)+1)
	if int(footer[9]) != len(levels) {
		return bad()
	}
	var offset uint64
	for l := range levels {
		count := pageCount(q, leafWidth(l))
		if binary.BigEndian.Uint64(footer[192+l*8:]) != offset || binary.BigEndian.Uint64(footer[224+l*8:]) != count {
			return bad()
		}
		levels[l] = LevelLayout{Level: l, Offset: offset, Pages: count}
		offset += count * PageBytes
	}
	if offset+PageBytes != uint64(fileBytes) {
		return bad()
	}
	// Reserved bytes are zero in the current format. This also catches damaged
	// unused level descriptors without adding a new footer version or checksum.
	for _, span := range [][2]int{{11, 16}, {192 + len(levels)*8, 224}, {224 + len(levels)*8, PageBytes}} {
		for _, b := range footer[span[0]:span[1]] {
			if b != 0 {
				return bad()
			}
		}
	}
	return s, levels, nil
}

func ValidateDiskPage(p *Page, state State, level int, id uint32) error {
	q := state.RecordCount / Capacity
	if level < 0 || level > rootLevel(q) || uint64(id) >= pageCount(q, leafWidth(level)) {
		return ErrIndex
	}
	expected := Capacity
	if level > 0 {
		children := pageCount(q, leafWidth(level-1))
		expected = int(min64(Capacity, children-uint64(id)*Capacity))
	}
	kind := byte(1)
	if level > 0 {
		kind = 2
	}
	if p[0] != kind || int(p[1]) != level || p.id() != id || p.count() != expected {
		return fmt.Errorf("%w: page identity/count", ErrIndex)
	}
	for i := 1; i < expected; i++ {
		if p.key(i-1).Compare(p.key(i)) >= 0 {
			return fmt.Errorf("%w: page key order", ErrIndex)
		}
	}
	return nil
}
func PageRoot(p *Page) Digest { return p.hash(1) }
func PageMaxKey(p *Page) Key  { return p.key(p.count() - 1) }
