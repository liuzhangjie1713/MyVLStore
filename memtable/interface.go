// Package memtable defines ordered in-memory writers and their configuration.
// Read and proof contracts are shared with disk tables through component.
package memtable

import (
	"errors"

	"VLStore/component"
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

// MemTable publishes whole nonempty ordered batches. Failed writes never publish
// a partial index state. Each snapshot fixes one version across its methods.
type MemTable interface {
	AppendBatch([]model.Record) error
	Snapshot() component.Snapshot
}

// These aliases preserve the existing API; new shared readers use component.
type Snapshot = component.Snapshot
type Checkpoint = component.Checkpoint
type Proof = component.Proof
type Verifier = component.Verifier
type ValueReader = component.ValueReader
type BatchValueReader = component.BatchValueReader
type ValueStore = component.ValueStore
type IndexExporter = component.IndexExporter

var (
	ErrFrozen       = component.ErrFrozen
	ErrCapacity     = component.ErrCapacity
	ErrOrder        = component.ErrOrder
	ErrNotFull      = component.ErrNotFull
	ErrProof        = component.ErrProof
	ErrInvalidRange = component.ErrInvalidRange
	ErrUnsupported  = component.ErrUnsupported
)
