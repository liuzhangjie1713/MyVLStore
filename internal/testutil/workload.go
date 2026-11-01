// Package testutil supplies deterministic workloads shared by component and engine tests.
package testutil

import (
	"errors"

	"VLStore/memtable"
	"VLStore/model"
)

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
