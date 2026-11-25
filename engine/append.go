package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"VLStore/component"
	"VLStore/disktable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

// WriteOptions separates atomicity from durability. Sync waits for the value
// logs covering this batch and the preceding prefix; it does not drain indexes.
type WriteOptions struct {
	Sync bool
}

// AppendBatch atomically publishes an ordered batch, with asynchronous durability.
// Success returns len(rows); failure returns zero, never an accepted prefix.
// After an I/O error the outcome may be unknown: recovery can retain the whole
// batch, but never part of it. Stop using the writer after such an error.
// Inputs must remain unchanged until the call returns. Afterwards callers may
// immediately reuse every record and body buffer; no hash work retains them.
func (e *Engine) AppendBatch(rows []model.Record) (written int, err error) {
	return e.AppendBatchWithOptions(rows, WriteOptions{})
}

func (e *Engine) AppendBatchWithOptions(rows []model.Record, opts WriteOptions) (written int, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return 0, ErrClosed
	}
	if e.cfg.ReadOnly {
		return 0, ErrReadOnly
	}
	if e.appendErr != nil {
		return 0, e.appendErr
	}
	if err := e.FlushError(); err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, errors.New("empty batch")
	}
	if opts.Sync && e.cfg.Flush.NoSync {
		return 0, errors.New("synchronous writes conflict with NoSync")
	}
	var bytes uint64
	for i, row := range rows {
		bytes += model.RecordHeaderBytes + uint64(len(row.Value))
		if bytes > disktable.MaxBatchBytes {
			return 0, fmt.Errorf("batch exceeds %d encoded bytes", disktable.MaxBatchBytes)
		}
		if i == 0 && e.haveKey && e.lastKey.Compare(row.Key) >= 0 || i > 0 && rows[i-1].Key.Compare(row.Key) >= 0 {
			return 0, component.ErrOrder
		}
	}
	start := e.State().TotalRecords
	if uint64(len(rows)) > ^uint64(0)-start {
		return 0, errors.New("sequence overflow")
	}
	// Private trees and the component directory can advance before publication.
	// On failure fence the writer rather than attempting to rewind filled arenas.
	mutated := false
	defer func() {
		if err != nil {
			if mutated {
				e.appendErr = err
			}
			written = 0
		}
	}()

	for written < len(rows) {
		if err := e.FlushError(); err != nil {
			return 0, err
		}
		remaining := int(e.layout.MaxRecords - e.active.State().RecordCount)
		end := written + remaining
		if end > len(rows) {
			end = len(rows)
		}
		var next *bmbtree.Tree
		var nextComponent *componentHandle
		var nextValues *disktable.ValueFile
		if end-written == remaining {
			next, nextComponent, nextValues, err = e.prepare(e.activeComponent.id+1, e.activeComponent.start+e.layout.MaxRecords)
			if err != nil {
				return 0, err
			}
		}
		mutated = true
		appendErr := e.appendFragment(start, uint64(len(rows)), uint64(written), rows[written:end], opts.Sync && end == len(rows))
		if appendErr != nil {
			if nextValues != nil {
				delete(e.dirtyLogs, nextValues)
				nextValues.Close()
				os.Remove(filepath.Join(e.cfg.Directory, fmt.Sprintf("%06d.vlog", nextComponent.id)))
			}
			return 0, appendErr
		}
		if next != nil {
			frozen := e.active.AcquireView()
			oldComponent, oldValues := e.activeComponent, e.activeValues
			oldComponent.current.Store(&published{view: e.active.Snapshot()})
			d := descriptor(uint64(len(e.frozen)), frozen.State())
			if err := e.index.Append(d); err != nil {
				delete(e.dirtyLogs, nextValues)
				nextValues.Close()
				os.Remove(filepath.Join(e.cfg.Directory, fmt.Sprintf("%06d.vlog", nextComponent.id)))
				// The global snapshot still fixes the previously accepted prefix.
				// Stop writes because the private memory writer has already advanced.
				e.appendErr = fmt.Errorf("index component %d: %w", d.ComponentID, err)
				return 0, e.appendErr
			}
			e.frozen = append(e.frozen, oldComponent)
			// An unpublished full view is never exposed as the active global tail.
			started := time.Now()
			e.jobs <- flushJob{component: oldComponent, frozen: frozen, values: oldValues}
			e.queueNanos.Add(uint64(time.Since(started)))
			e.active, e.activeComponent, e.activeValues = next, nextComponent, nextValues
			e.files = append(e.files, nextValues)
		}
		written = end
	}
	if opts.Sync {
		if err := e.syncLogs(); err != nil {
			return 0, err
		}
	}
	e.lastKey, e.haveKey = rows[len(rows)-1].Key, true
	e.publish()
	return written, nil
}

// syncLogs is called under the writer lock. A later synchronous batch also
// protects all earlier asynchronous batches, including logs awaiting Flush.
func (e *Engine) syncLogs() error {
	for values := range e.dirtyLogs {
		if err := values.Sync(); err != nil {
			return err
		}
	}
	if e.directoryDirty {
		dir, err := os.Open(e.cfg.Directory)
		if err != nil {
			return err
		}
		err = errors.Join(dir.Sync(), dir.Close())
		if err != nil {
			return err
		}
	}
	clear(e.dirtyLogs)
	e.directoryDirty = false
	return nil
}
