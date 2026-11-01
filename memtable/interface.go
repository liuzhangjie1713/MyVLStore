// Package memtable defines the contracts shared by in-memory components.
// Concrete algorithms live in subpackages; this package never imports them.
package memtable

import (
	"errors"
	"io"

	"VLStore/model"
)

type Config struct {
	Algorithm        model.Algorithm
	MaxRecords       uint64
	ValueHashWorkers int
}

func DefaultConfig() Config { return Config{model.SHA256, 1 << 20, 1} }

func (c Config) Validate() error {
	if c.Algorithm != model.SHA256 && c.Algorithm != model.BLAKE3 {
		return errors.New("unsupported hash algorithm")
	}
	if c.MaxRecords == 0 {
		return errors.New("capacity must be positive")
	}
	if c.ValueHashWorkers < 1 {
		return errors.New("value hash workers must be positive")
	}
	return nil
}

var (
	ErrFrozen       = errors.New("component is frozen")
	ErrCapacity     = errors.New("batch exceeds component capacity")
	ErrOrder        = errors.New("keys must be strictly increasing")
	ErrNotFull      = errors.New("component has not reached its freeze capacity")
	ErrProof        = errors.New("invalid proof")
	ErrInvalidRange = errors.New("invalid range")
	ErrUnsupported  = errors.New("operation is not supported by this implementation")
)

// MemTable publishes whole nonempty ordered batches. Failed writes never publish a
// partial index state. Each Snapshot fixes one version across all its methods.
type MemTable interface {
	AppendBatch([]model.Record) error
	Snapshot() Snapshot
}

// Snapshot remains stable after later writes. Range is closed and ordered.
// Returned record bodies belong to the caller. A genuinely unavailable proof
// capability must return ErrUnsupported, never an empty successful proof.
type Snapshot interface {
	Count() uint64
	Frozen() bool
	Checkpoint() Checkpoint
	Get(model.Key) (model.Record, bool, error)
	Range(lo, hi model.Key) ([]model.Record, error)
	ProveGet(model.Key) (model.Record, bool, Proof, error)
	ProveRange(lo, hi model.Key) ([]model.Record, Proof, error)
	ProveConsistency(old Checkpoint) (Proof, error)
}

// Checkpoint exposes only common metadata. The concrete descriptor retains all
// implementation-specific fields and is authenticated by the matching Verifier.
type Checkpoint interface {
	Kind() string
	FormatVersion() uint8
	RootDigest() model.Digest
	Count() uint64
	Bounds() (lo, hi model.Key, nonempty bool)
}

// Proof preserves each implementation's structured format. PayloadBytes counts
// its field payload, not serialized framing or checkpoint transport costs.
type Proof interface {
	FormatVersion() uint8
	PayloadBytes() int
}

// Verifier is independent of server-side tree objects and ValueStore. Roots
// must come from the caller's accepted checkpoints or external trust anchors.
type Verifier interface {
	VerifyGet(root model.Digest, state Checkpoint, key model.Key, row model.Record, found bool, proof Proof) error
	VerifyRange(root model.Digest, state Checkpoint, lo, hi model.Key, rows []model.Record, proof Proof) error
	VerifyConsistency(oldRoot model.Digest, old Checkpoint, nextRoot model.Digest, next Checkpoint, proof Proof) error
}

// ValueReader reads complete key-value records from caller-owned storage.
type ValueReader interface {
	Read(model.RecordRef) (model.Record, error)
}

// BatchValueReader optionally coalesces reads while returning owned records.
type BatchValueReader interface {
	ValueReader
	ReadBatch([]model.RecordRef) ([]model.Record, error)
}

type ValueStore interface {
	ValueReader
	AppendBatch([]model.Record) ([]model.RecordRef, error)
}

// IndexExporter is optional: native page/file layouts are implementation-specific.
type IndexExporter interface {
	WriteIndexTo(io.Writer) (int64, error)
}
