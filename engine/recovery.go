package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"VLStore/disktable"
	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
)

type logCursor struct{ id, offset uint64 }

type recoveredFragment struct {
	id     uint64
	values *disktable.ValueFile
	frame  disktable.BatchFragment
}

func componentPath(directory string, id uint64, ext string) string {
	return filepath.Join(directory, fmt.Sprintf("%06d%s", id, ext))
}

// Persist each newly created directory entry, including nested database paths.
// Syncing a database directory alone does not persist its name in its parent.
func createDirectory(directory string, synced bool) error {
	var created []string
	for path := filepath.Clean(directory); ; path = filepath.Dir(path) {
		_, err := os.Stat(path)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		created = append(created, path)
		if filepath.Dir(path) == path {
			return err
		}
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	if synced {
		for _, path := range created {
			parent, err := os.Open(filepath.Dir(path))
			if err != nil {
				return err
			}
			if err := errors.Join(parent.Sync(), parent.Close()); err != nil {
				return err
			}
		}
	}
	return nil
}

// recoverTail runs under the exclusive directory lock, before Open exposes the
// engine. It never adopts an index file as evidence of a committed batch.
func (e *Engine) recoverTail(manifest datasetManifest) error {
	if err := validateRecoveryFiles(e.cfg.Directory); err != nil {
		return err
	}
	logs := map[uint64]*disktable.ValueFile{e.activeComponent.id: e.activeValues}
	get := func(id uint64) (*disktable.ValueFile, error) {
		if values := logs[id]; values != nil {
			return values, nil
		}
		values, err := disktable.OpenExistingValueFile(componentPath(e.cfg.Directory, id, ".vlog"))
		if err != nil {
			return nil, err
		}
		if !values.Framed() {
			values.Close()
			return nil, disktable.ErrCorruptLog
		}
		logs[id] = values
		e.files = append(e.files, values)
		// A complete file seen after process exit may still only be in the OS
		// cache. Persist both its header/data and its directory entry before
		// a later synchronous write can acknowledge this recovered prefix.
		e.dirtyLogs[values] = true
		e.directoryDirty = true
		return values, nil
	}
	cursor := logCursor{e.activeComponent.id, manifest.ActiveLogEnd}
	for {
		fragments, next, err := e.readRecoveryBatch(cursor, get)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			// Discard the entire unfinished batch, including its earlier files.
			break
		}
		if err != nil {
			return err
		}
		for _, part := range fragments {
			if e.activeComponent.id != part.id || e.activeValues != part.values {
				return disktable.ErrCorruptLog
			}
			if err := e.active.RestoreBatch(part.frame.Rows, part.frame.Refs); err != nil {
				return fmt.Errorf("replay batch %d: %w", part.frame.Start, err)
			}
			e.dirtyLogs[part.values] = true
			if !e.active.AcquireView().Frozen() {
				continue
			}
			frozen := e.active.AcquireView()
			c := e.activeComponent
			c.current.Store(&published{view: e.active.Snapshot()})
			if err := e.index.Append(descriptor(uint64(len(e.frozen)), frozen.State())); err != nil {
				return err
			}
			e.frozen = append(e.frozen, c)
			if err := e.recoverFrozen(flushJob{component: c, frozen: frozen, values: part.values}); err != nil {
				return err
			}
			id, start := c.id+1, c.start+e.layout.MaxRecords
			values, err := get(id)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				// The canonical empty tail can be recreated after an exact-K end.
				if !errors.Is(err, os.ErrNotExist) {
					if err := os.Remove(componentPath(e.cfg.Directory, id, ".vlog")); err != nil {
						return err
					}
				}
				tree, handle, created, err := e.prepare(id, start)
				if err != nil {
					return err
				}
				e.active, e.activeComponent, e.activeValues = tree, handle, created
				logs[id] = created
				e.files = append(e.files, created)
			} else if err != nil {
				return err
			} else {
				tree, err := bmbtree.NewWithVersion(id, start, e.memoryConfig(), values, e.cfg.BMBVersion)
				if err != nil {
					return err
				}
				handle := &componentHandle{id: id, start: start}
				handle.current.Store(&published{view: tree.Snapshot()})
				e.active, e.activeComponent, e.activeValues = tree, handle, values
			}
		}
		last := fragments[len(fragments)-1].frame.Rows
		e.lastKey, e.haveKey = last[len(last)-1].Key, true
		e.publish()
		cursor = next
	}
	if e.activeComponent.id != cursor.id {
		return disktable.ErrCorruptLog
	}
	if e.activeValues.Size() != cursor.offset {
		if err := e.activeValues.Truncate(cursor.offset); err != nil {
			return err
		}
		e.dirtyLogs[e.activeValues] = true
	}
	if err := e.removeRecoverySuffix(cursor.id, logs); err != nil {
		return err
	}
	if !e.cfg.Flush.NoSync {
		return e.syncLogs()
	}
	return nil
}

func (e *Engine) memoryConfig() memtable.Config {
	workers := 1
	if e.cfg.WriteOptimizations&ParallelRecordHash != 0 {
		workers = e.cfg.ValueHashWorkers
	}
	return memtable.Config{Algorithm: e.cfg.Algorithm, MaxRecords: e.layout.MaxRecords, ValueHashWorkers: workers}
}

func (e *Engine) restoreTree(values *disktable.ValueFile, id, start, end, count uint64) (*bmbtree.Tree, error) {
	tree, err := bmbtree.NewWithVersion(id, start, e.memoryConfig(), values, e.cfg.BMBVersion)
	if err != nil {
		return nil, err
	}
	if err := restoreActive(tree, values, end, count); err != nil {
		return nil, err
	}
	return tree, nil
}

func (e *Engine) readRecoveryBatch(cursor logCursor, get func(uint64) (*disktable.ValueFile, error)) ([]recoveredFragment, logCursor, error) {
	var parts []recoveredFragment
	start := e.State().TotalRecords
	var count, seen, bytes uint64
	for {
		values, err := get(cursor.id)
		if errors.Is(err, os.ErrNotExist) {
			return nil, cursor, io.EOF
		}
		if err != nil {
			return nil, cursor, err
		}
		frame, err := values.ReadFragment(context.Background(), cursor.offset)
		if err != nil {
			return nil, cursor, err
		}
		if len(parts) == 0 {
			count = frame.Count
		}
		if frame.Start != start || frame.Count != count || frame.First != seen || uint64(len(frame.Rows)) > e.layout.MaxRecords-(start+seen)%e.layout.MaxRecords {
			return nil, cursor, disktable.ErrCorruptLog
		}
		for _, ref := range frame.Refs {
			bytes += ref.Size
		}
		if bytes > disktable.MaxBatchBytes {
			return nil, cursor, disktable.ErrCorruptLog
		}
		parts = append(parts, recoveredFragment{cursor.id, values, frame})
		seen += uint64(len(frame.Rows))
		cursor.offset = frame.End
		if (start+seen)%e.layout.MaxRecords == 0 {
			if frame.End != values.Size() {
				return nil, cursor, disktable.ErrCorruptLog
			}
			cursor.id++
			cursor.offset = disktable.ValueFileHeaderBytes
		}
		if seen == count {
			return parts, cursor, nil
		}
	}
}

// A derived index can be reused only if its logical root matches the replay.
func (e *Engine) recoverFrozen(job flushJob) error {
	path := componentPath(e.cfg.Directory, job.component.id, ".idx")
	opts := e.cfg.Flush.ReadOptions
	root := job.frozen.State().Root
	opts.ExpectedRoot = &root
	table, err := disktable.OpenBMB(path, job.values, opts)
	if err != nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		table, err = disktable.FlushBMB(context.Background(), path, job.frozen, job.values, e.cfg.Flush)
		if err != nil {
			return err
		}
	}
	e.disks = append(e.disks, table)
	job.component.current.Store(&published{view: table.Snapshot(), disk: true})
	return nil
}

func recoveryFile(name string) (id uint64, ext string, temporary bool, err error) {
	if strings.HasPrefix(name, datasetManifestName+".tmp-") {
		return 0, "", true, nil
	}
	base := name
	if pos := strings.Index(base, ".idx.tmp-"); pos >= 0 {
		base = base[:pos] + ".idx"
		temporary = true
	}
	ext = filepath.Ext(base)
	if ext != ".vlog" && ext != ".idx" {
		if strings.Contains(name, ".idx") || strings.HasSuffix(name, ".vlog") {
			return 0, "", false, ErrUncommitted
		}
		return 0, "", false, nil
	}
	id, err = strconv.ParseUint(strings.TrimSuffix(base, ext), 10, 64)
	if err != nil || id == 0 || base != fmt.Sprintf("%06d%s", id, ext) {
		return 0, "", false, ErrUncommitted
	}
	return id, ext, temporary, nil
}

func validateRecoveryFiles(directory string) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if _, _, _, err := recoveryFile(entry.Name()); err != nil {
			return fmt.Errorf("%w: %s", err, entry.Name())
		}
	}
	return nil
}

func (e *Engine) removeRecoverySuffix(activeID uint64, logs map[uint64]*disktable.ValueFile) error {
	removed := make(map[*disktable.ValueFile]bool)
	for id, values := range logs {
		if id > activeID {
			if err := values.Close(); err != nil {
				return err
			}
			removed[values] = true
			delete(e.dirtyLogs, values)
		}
	}
	kept := e.files[:0]
	for _, values := range e.files {
		if !removed[values] {
			kept = append(kept, values)
		}
	}
	e.files = kept
	entries, err := os.ReadDir(e.cfg.Directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		id, ext, temporary, err := recoveryFile(entry.Name())
		if err != nil {
			return err
		}
		if temporary || ext == ".vlog" && id > activeID || ext == ".idx" && id >= activeID {
			if err := os.Remove(filepath.Join(e.cfg.Directory, entry.Name())); err != nil {
				return err
			}
			e.directoryDirty = true
		}
	}
	return nil
}
