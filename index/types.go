package index

import (
	"encoding/binary"
	"errors"

	"VLStore/model"
)

var (
	ErrProof      = errors.New("invalid component index proof")
	ErrDescriptor = errors.New("invalid component descriptor")
)

// Descriptor commits a component's identity, logical positions, bounds and root.
// Physical files and component backends remain owned by the engine.
type Descriptor struct {
	Index, ComponentID, StartSeq, RecordCount uint64
	MinKey, MaxKey                            model.Key
	Root                                      model.Digest
}

// Encode preserves the existing fixed 96-byte descriptor payload.
func (d Descriptor) Encode() [96]byte {
	var data [96]byte
	off := 0
	for _, n := range [...]uint64{d.Index, d.ComponentID, d.StartSeq, d.RecordCount} {
		binary.BigEndian.PutUint64(data[off:off+8], n)
		off += 8
	}
	off += copy(data[off:], d.MinKey[:])
	off += copy(data[off:], d.MaxKey[:])
	copy(data[off:], d.Root[:])
	return data
}

// State roots must be anchored by the caller's accepted global checkpoint.
// The matching implementation is selected by trusted configuration.
type State struct {
	Algorithm model.Algorithm
	Count     uint64
	Root      model.Digest
}

// Proof is an implementation-owned, JSON-round-trippable payload. Kind and
// Version are checked by the configured verifier and never choose a verifier.
type Proof struct {
	Kind    string
	Version uint8
	Data    []byte
}

func (p Proof) PayloadBytes() int { return len(p.Kind) + 1 + len(p.Data) }

// Stats counts commitment work, independently of an implementation's tree shape.
type Stats struct{ LeafHashes, ParentHashes, RootHashes uint64 }
