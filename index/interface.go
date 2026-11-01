// Package index defines append-only indexes over frozen storage components.
// Implementations own their ordered directory, commitment and proof formats.
package index

import "VLStore/model"

// Factory is trusted application configuration, never selected by proof data.
// A nil engine factory selects the ordinary MMR implementation.
type Factory interface {
	Kind() string
	New(model.Algorithm) (Index, error)
	Verifier() Verifier
}

// The owner serializes Append and Snapshot. Failed appends leave the index
// unchanged; published snapshots support concurrent reads during later appends.
type Index interface {
	Append(Descriptor) error
	Snapshot() Snapshot
}

// Snapshot fixes an immutable directory prefix. Bounds returns the intersecting
// component positions [first,end); gaps may have first == end.
type Snapshot interface {
	State() State
	Descriptor(position uint64) Descriptor
	Bounds(lo, hi model.Key) (first, end uint64, err error)
	ProveRange(first, end uint64) (Proof, error)
	ProveExtension(old State, bridge Descriptor) (Proof, error)
	Stats() Stats
}

// Verifier authenticates supplied descriptors without accessing an index or files.
// Extension verification binds bridge at position old.Count to the new root.
type Verifier interface {
	EmptyRoot(model.Algorithm) (model.Digest, error)
	VerifyRange(State, uint64, uint64, []Descriptor, Proof) error
	VerifyExtension(old, next State, bridge Descriptor, proof Proof) error
}
