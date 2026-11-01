// Package bench assembles implementations and shared research workloads.
// Registration belongs here, never in the parent memtable contract package.
package bench

import (
	"errors"

	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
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

// OrderedRecords creates owned, deterministic records with even keys, leaving
// odd keys for missing-point queries. Workload setup is outside benchmark timers.
func OrderedRecords(n, valueBytes int) []model.Record {
	rows := make([]model.Record, n)
	values := make([]byte, n*valueBytes)
	for i := range rows {
		lo, hi := i*valueBytes, (i+1)*valueBytes
		value := values[lo:hi:hi]
		for j := range value {
			value[j] = byte((i + j) % 251)
		}
		rows[i] = model.Record{Key: model.KeyFromUint64(uint64(i) * 2), Value: value}
	}
	return rows
}

func AppendInBatches(table memtable.MemTable, rows []model.Record, batch int) error {
	if batch <= 0 {
		return errors.New("batch size must be positive")
	}
	for start := 0; start < len(rows); start += batch {
		end := start + batch
		if end > len(rows) {
			end = len(rows)
		}
		if err := table.AppendBatch(rows[start:end]); err != nil {
			return err
		}
	}
	return nil
}
