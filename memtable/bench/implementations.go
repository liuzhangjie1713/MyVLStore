// Package bench assembles implementations and shared research workloads.
// Registration belongs here, never in the parent memtable contract package.
package bench

import (
	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
)

type Implementation struct {
	Name     string
	New      func(componentID, startSeq uint64, cfg memtable.Config, values memtable.ValueStore) (memtable.MemTable, error)
	Verifier memtable.Verifier
}

// Implementations is the only catalog to extend when adding a new baseline.
// The historical memtable implementations do not satisfy the new contracts.
func Implementations() []Implementation {
	return []Implementation{{
		Name: bmbtree.Kind,
		New: func(id, seq uint64, cfg memtable.Config, values memtable.ValueStore) (memtable.MemTable, error) {
			return bmbtree.New(id, seq, cfg, values)
		},
		Verifier: bmbtree.Verifier{},
	}}
}
