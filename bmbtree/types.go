// Package bmbtree implements the paged BMB+Tree research prototype.
// Verifiers require an accepted State and the ordered, unique-key invariant.
package bmbtree

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	PageBytes  = 4096
	Capacity   = 32
	MaxHeight  = 4
	MaxRecords = 1 << 20
)

type Key [16]byte
type Digest [32]byte

func NewKey(timestamp, seq uint64) (k Key) {
	binary.BigEndian.PutUint64(k[:8], timestamp)
	binary.BigEndian.PutUint64(k[8:], seq)
	return
}
func KeyFromUint64(v uint64) Key    { return NewKey(0, v) }
func (k Key) Compare(other Key) int { return bytes.Compare(k[:], other[:]) }

type Algorithm uint8

const (
	SHA256 Algorithm = 1
	BLAKE3 Algorithm = 2
)

type Config struct {
	Algorithm  Algorithm
	MaxRecords uint64
	// ValueHashWorkers affects scheduling, not the commitment format.
	ValueHashWorkers int
}

func DefaultConfig() Config { return Config{SHA256, MaxRecords, 1} }
func (c Config) validate() error {
	if c.Algorithm != SHA256 && c.Algorithm != BLAKE3 {
		return errors.New("unsupported hash algorithm")
	}
	if c.MaxRecords == 0 || c.MaxRecords > MaxRecords || c.MaxRecords%Capacity != 0 {
		return errors.New("capacity must be a multiple of 32, at most 2^20")
	}
	if c.ValueHashWorkers < 1 {
		return errors.New("ValueHashWorkers must be positive")
	}
	return nil
}

type Record struct {
	Key   Key
	Value []byte
}
type ValueRef struct {
	Offset uint64
	Length uint32
}
type Entry struct {
	Key       Key
	ValueHash Digest
	Ref       ValueRef
}
type RecordHeader struct {
	Key       Key
	ValueHash Digest
}

// State is a trusted checkpoint descriptor. Root alone does not bind the
// component identity, count, key bounds, or configuration.
type State struct {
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
	ErrFrozen   = errors.New("component is frozen")
	ErrCapacity = errors.New("batch exceeds component capacity")
	ErrOrder    = errors.New("keys must be strictly increasing")
	ErrNotFull  = errors.New("component has not reached its freeze capacity")
	ErrProof    = errors.New("invalid proof")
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

func checkState(s State) error {
	if err := (Config{s.Algorithm, s.MaxRecords, 1}).validate(); err != nil {
		return err
	}
	if s.RecordCount > s.MaxRecords || s.StartSeq > ^uint64(0)-s.RecordCount {
		return ErrProof
	}
	h := hashing{s.Algorithm}
	if h.component(s.MainRoot, s.MainMaxKey, s.BufferRoot) != s.Root {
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
func sameComponent(a, b State) bool {
	return a.ComponentID == b.ComponentID && a.StartSeq == b.StartSeq && a.Algorithm == b.Algorithm && a.MaxRecords == b.MaxRecords
}
func badProof(reason string) error { return fmt.Errorf("%w: %s", ErrProof, reason) }
