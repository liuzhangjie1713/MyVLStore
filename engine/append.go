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

// AppendBatch splits an ordered input at component boundaries. Each component
// publishes atomically; written reports the accepted prefix if a later file or
// flush error occurs. A full queue provides backpressure while readers continue.
func (e *Engine) AppendBatch(rows []model.Record) (written int, err error) {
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
	for i, row := range rows {
		if uint64(len(row.Value)) > uint64(^uint32(0)) {
			return 0, errors.New("value too large")
		}
		if i == 0 && e.haveKey && e.lastKey.Compare(row.Key) >= 0 || i > 0 && rows[i-1].Key.Compare(row.Key) >= 0 {
			return 0, component.ErrOrder
		}
	}

	for written < len(rows) {
		if err := e.FlushError(); err != nil {
			return written, err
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
				return written, err
			}
		}
		if err := e.active.AppendBatch(rows[written:end]); err != nil {
			if nextValues != nil {
				nextValues.Close()
				os.Remove(filepath.Join(e.cfg.Directory, fmt.Sprintf("%06d.vlog", nextComponent.id)))
			}
			return written, err
		}
		if next != nil {
			frozen := e.active.AcquireView()
			oldComponent, oldValues := e.activeComponent, e.activeValues
			oldComponent.current.Store(&published{view: e.active.Snapshot()})
			d := descriptor(uint64(len(e.frozen)), frozen.State())
			if err := e.index.Append(d); err != nil {
				nextValues.Close()
				os.Remove(filepath.Join(e.cfg.Directory, fmt.Sprintf("%06d.vlog", nextComponent.id)))
				// The global snapshot still fixes the previously accepted prefix.
				// Stop writes because the private memory writer has already advanced.
				e.appendErr = fmt.Errorf("index component %d: %w", d.ComponentID, err)
				return written, e.appendErr
			}
			e.frozen = append(e.frozen, oldComponent)
			// An unpublished full view is never exposed as the active global tail.
			started := time.Now()
			e.jobs <- flushJob{component: oldComponent, frozen: frozen, values: oldValues}
			e.queueNanos.Add(uint64(time.Since(started)))
			e.active, e.activeComponent, e.activeValues = next, nextComponent, nextValues
			e.files = append(e.files, nextValues)
		}
		e.lastKey, e.haveKey = rows[end-1].Key, true
		e.publish()
		written = end
	}

	return written, nil
}
