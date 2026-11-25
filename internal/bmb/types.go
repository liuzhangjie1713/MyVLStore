// Package bmb implements the paged BMB+Tree research prototype.
// Verifiers authenticate supplied State metadata against independently trusted
// roots and require the ordered, unique-key invariant.
package bmb

import (
	"errors"
	"fmt"

	"VLStore/component"
	"VLStore/memtable"
	"VLStore/model"
)

const (
	// ProtocolVersion identifies the metadata-bound component commitment.
	ProtocolVersion    uint8 = 2
	CompactTailVersion uint8 = 3
	PageBytes                = 4096
	Capacity                 = 32
	MaxHeight                = 4
	MaxRecords               = 1 << 20
)

// Aliases keep the native algorithm API concise while sharing engine types.
type Key = model.Key
type Digest = model.Digest
type Algorithm = model.Algorithm
type Record = model.Record
type RecordRef = model.RecordRef
type Entry = model.Entry
type RecordHeader = model.RecordHeader
type Config = memtable.Config

const (
	SHA256 = model.SHA256
	BLAKE3 = model.BLAKE3
)

func NewKey(timestamp, seq uint64) Key { return model.NewKey(timestamp, seq) }
func KeyFromUint64(v uint64) Key       { return model.KeyFromUint64(v) }
func DefaultConfig() Config            { return memtable.DefaultConfig() }

func validateConfig(c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.MaxRecords > MaxRecords || c.MaxRecords%Capacity != 0 {
		return errors.New("capacity must be a multiple of 32, at most 2^20")
	}
	return nil
}

// State is a checkpoint descriptor. Root binds every other field using the
// versioned component encoding. Verification requires an independently trusted
// root; a self-consistent State supplied by a server is not a trust anchor.
type State struct {
	Version     uint8
	Algorithm   Algorithm
	MaxRecords  uint64
	ComponentID uint64
	StartSeq    uint64
	RecordCount uint64
	MinKey      Key
	MainMaxKey  Key
	MaxKey      Key
	MainRoot    Digest
	BufferRoot  Digest
	Root        Digest
}

var (
	ErrFrozen       = component.ErrFrozen
	ErrCapacity     = component.ErrCapacity
	ErrOrder        = component.ErrOrder
	ErrNotFull      = component.ErrNotFull
	ErrProof        = component.ErrProof
	ErrInvalidRange = component.ErrInvalidRange
)

// Stats counts index-maintenance work for one published batch. Values and
// historical snapshots are not included in PageBytesReserved.
type Stats struct {
	SlotHashes        uint64
	MicroHashes       uint64
	ComponentHashes   uint64
	MainMicroHashes   uint64
	OldPagesCopied    uint64
	NewLeafPages      uint64
	PageBytesReserved uint64
}

func pageCount(q, width uint64) uint64 { return (q + width - 1) / width }
func leafWidth(level int) uint64       { return uint64(1) << (5 * level) }
func recordWidth(level int) uint64     { return leafWidth(level) * Capacity }
func rootLevel(q uint64) int {
	l := 0
	for q > leafWidth(l) {
		l++
	}
	return l
}
func min64(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
}

func validVersion(version uint8) bool {
	return version == ProtocolVersion || version == CompactTailVersion
}

func checkState(s State) error {
	if !validVersion(s.Version) {
		return badProof("unsupported checkpoint version")
	}
	if err := validateConfig(Config{Algorithm: s.Algorithm, MaxRecords: s.MaxRecords, ValueHashWorkers: 1}); err != nil {
		return err
	}
	if s.RecordCount > s.MaxRecords || s.StartSeq > ^uint64(0)-s.RecordCount {
		return ErrProof
	}
	h := hashing{s.Algorithm}
	if h.component(s) != s.Root {
		return ErrProof
	}
	if s.RecordCount/Capacity == 0 && (s.MainRoot != h.sum(nil) || s.MainMaxKey != (Key{})) {
		return ErrProof
	}
	if s.RecordCount%Capacity == 0 && s.BufferRoot != h.empty()[5] {
		return ErrProof
	}
	if s.RecordCount == 0 && (s.MinKey != (Key{}) || s.MaxKey != (Key{})) {
		return ErrProof
	}
	if s.RecordCount > 0 && s.MinKey.Compare(s.MaxKey) > 0 {
		return ErrProof
	}
	if s.RecordCount > 0 && s.RecordCount%Capacity == 0 && s.MainMaxKey != s.MaxKey {
		return ErrProof
	}
	return nil
}

func checkStateRoot(root Digest, s State) error {
	if s.Root != root {
		return badProof("checkpoint does not match trusted root")
	}
	return checkState(s)
}

func sameComponent(a, b State) bool {
	return a.Version == b.Version && a.ComponentID == b.ComponentID && a.StartSeq == b.StartSeq && a.Algorithm == b.Algorithm && a.MaxRecords == b.MaxRecords
}
func badProof(reason string) error { return fmt.Errorf("%w: %s", ErrProof, reason) }

// ValidateState authenticates a checkpoint without accessing pages or values.
func ValidateState(root Digest, state State) error { return checkStateRoot(root, state) }

// FrozenState reconstructs the committed state of a full component from this
// state's validated configuration. Its returned root still needs an anchor.
func (s State) FrozenState(componentID, startSeq uint64, minKey, maxKey Key, mainRoot Digest) State {
	h := hashing{s.Algorithm}
	frozen := State{
		Version: s.Version, Algorithm: s.Algorithm, MaxRecords: s.MaxRecords,
		ComponentID: componentID, StartSeq: startSeq, RecordCount: s.MaxRecords,
		MinKey: minKey, MainMaxKey: maxKey, MaxKey: maxKey,
		MainRoot: mainRoot, BufferRoot: h.empty()[5],
	}
	frozen.Root = h.component(frozen)
	return frozen
}
