// Package engine combines BMB components with an append-only MMR, immutable
// global checkpoints and independently verifiable cross-component proofs.
package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"VLStore/disktable"
	"VLStore/internal/mmr"
	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

var ErrClosed = errors.New("engine is closed")

type Config struct {
	Directory  string
	Memory     memtable.Config
	QueueDepth int
	Flush      disktable.FlushOptions
}

func DefaultConfig(directory string) Config {
	return Config{Directory: directory, Memory: memtable.DefaultConfig(), QueueDepth: 2}
}

type published struct {
	view memtable.Snapshot
	disk bool
}
type component struct {
	id, start uint64
	current   atomic.Pointer[published]
}
type flushJob struct {
	component *component
	frozen    *bmbtree.View
	values    *disktable.ValueFile
	barrier   chan error
}
type flushFunc func(context.Context, string, *bmbtree.View, *disktable.ValueFile, disktable.FlushOptions) (*disktable.BMBTable, error)

type Engine struct {
	mu                              sync.Mutex
	cfg                             Config
	active                          *bmbtree.Tree
	activeComponent                 *component
	activeValues                    *disktable.ValueFile
	current                         atomic.Pointer[Snapshot]
	frozen                          []frozenSlot
	mountains                       *mmr.Tree
	engineHashes                    atomic.Uint64
	lastKey                         model.Key
	haveKey, closed                 bool
	jobs                            chan flushJob
	done                            chan struct{}
	statusMu                        sync.Mutex
	flushErr                        error
	files                           []*disktable.ValueFile
	disks                           []*disktable.BMBTable // background worker writes; Close reads after done
	queueNanos, flushNanos, flushes atomic.Uint64
	flush                           flushFunc
	closeOnce                       sync.Once
	closeErr                        error
}

// Open starts a fresh experiment directory. Reopening an existing dataset needs
// a recovery/catalog protocol and is intentionally rejected by this prototype.
func Open(cfg Config) (*Engine, error) {
	if err := cfg.Memory.Validate(); err != nil {
		return nil, err
	}
	if cfg.Directory == "" || cfg.QueueDepth < 1 || cfg.Memory.MaxRecords > bmbtree.MaxRecords || cfg.Memory.MaxRecords%bmbtree.Capacity != 0 || cfg.Flush.ReadOptions.InternalCache > disktable.CacheNone || cfg.Flush.ReadOptions.ExpectedRoot != nil {
		return nil, errors.New("invalid engine configuration")
	}
	if err := os.MkdirAll(cfg.Directory, 0700); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(cfg.Directory)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() == datasetManifestName || strings.HasSuffix(entry.Name(), ".vlog") || strings.Contains(entry.Name(), ".idx") {
			return nil, errors.New("engine requires a fresh component directory")
		}
	}
	e := &Engine{cfg: cfg, jobs: make(chan flushJob, cfg.QueueDepth), done: make(chan struct{}), flush: disktable.FlushBMB}

	tree, c, values, err := e.prepare(1, 0)
	if err != nil {
		return nil, err
	}
	mountains, err := mmr.New(cfg.Memory.Algorithm)
	if err != nil {
		values.Close()
		os.Remove(filepath.Join(cfg.Directory, "000001.vlog"))
		return nil, err
	}
	e.active, e.activeComponent, e.activeValues = tree, c, values
	e.files = append(e.files, values)
	e.mountains = mountains
	e.publish()
	go e.run()
	return e, nil
}

func (e *Engine) prepare(id, start uint64) (*bmbtree.Tree, *component, *disktable.ValueFile, error) {
	path := filepath.Join(e.cfg.Directory, fmt.Sprintf("%06d.vlog", id))
	values, err := disktable.CreateValueFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	tree, err := bmbtree.New(id, start, e.cfg.Memory, values)
	if err != nil {
		values.Close()
		os.Remove(path)
		return nil, nil, nil, err
	}
	c := &component{id: id, start: start}
	c.current.Store(&published{view: tree.Snapshot()})
	return tree, c, values, nil
}
func (e *Engine) publish() {
	active := e.active.Snapshot()
	cp, _ := localState(active.Checkpoint())
	view := e.mountains.View()
	state := checkpointState(cp, e.frozen, view)
	e.engineHashes.Add(1)
	e.current.Store(&Snapshot{state: state, frozen: e.frozen, active: active, mmr: view})
}

// checkpointState builds the same logical checkpoint for a running engine and
// a reopened dataset, independently of the physical component backends.
func checkpointState(cp bmbtree.State, frozen []frozenSlot, view mmr.View) State {
	state := State{Algorithm: cp.Algorithm, MaxCompRecords: cp.MaxRecords, TotalRecords: view.Count()*cp.MaxRecords + cp.RecordCount, FrozenRoot: view.Root(), ActiveState: cp, MinKey: cp.MinKey, MaxKey: cp.MaxKey}
	if len(frozen) > 0 {
		state.MinKey = frozen[0].desc.MinKey
		state.FrozenMaxKey = frozen[len(frozen)-1].desc.MaxKey
		if cp.RecordCount == 0 {
			state.MaxKey = state.FrozenMaxKey
		}
	}
	state.Root = state.hash()
	return state
}

// AppendBatch splits an ordered input at component boundaries. Each component
// publishes atomically; written reports the accepted prefix if a later file or
// flush error occurs. A full queue provides backpressure while readers continue.
func (e *Engine) AppendBatch(rows []model.Record) (written int, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return 0, ErrClosed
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
			return 0, memtable.ErrOrder
		}
	}

	for written < len(rows) {
		if err := e.FlushError(); err != nil {
			return written, err
		}
		remaining := int(e.cfg.Memory.MaxRecords - e.active.State().RecordCount)
		end := written + remaining
		if end > len(rows) {
			end = len(rows)
		}
		var next *bmbtree.Tree
		var nextComponent *component
		var nextValues *disktable.ValueFile
		if end-written == remaining {
			next, nextComponent, nextValues, err = e.prepare(e.activeComponent.id+1, e.activeComponent.start+e.cfg.Memory.MaxRecords)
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
			// Capacity validation keeps this well below the MMR's uint64 node bound.
			if err := e.mountains.Append(d.hash(e.cfg.Memory.Algorithm)); err != nil {
				panic(err)
			}
			e.frozen = append(e.frozen, frozenSlot{d, oldComponent})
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

type ComponentSnapshot struct {
	ID, StartSeq uint64
	OnDisk       bool
	View         memtable.Snapshot
}

// Components captures stable component snapshots in append order, including the
// active (possibly empty) tail. Flush swaps storage only; it never changes roots.
// Finish all uses before Engine.Close. Authenticated clients use the global
// Snapshot proof methods rather than trusting this diagnostic list.
func (e *Engine) Components() []ComponentSnapshot {
	s := e.Snapshot()
	if s == nil {
		return nil
	}
	out := make([]ComponentSnapshot, 0, len(s.frozen)+1)
	for _, slot := range s.frozen {
		p := slot.component.current.Load()
		out = append(out, ComponentSnapshot{ID: slot.desc.ComponentID, StartSeq: slot.desc.StartSeq, OnDisk: p.disk, View: p.view})
	}
	out = append(out, ComponentSnapshot{ID: s.state.ActiveState.ComponentID, StartSeq: s.state.ActiveState.StartSeq, View: s.active})
	return out
}

func (e *Engine) FlushError() error { e.statusMu.Lock(); defer e.statusMu.Unlock(); return e.flushErr }
func (e *Engine) setFlushError(err error) {
	e.statusMu.Lock()
	defer e.statusMu.Unlock()
	e.flushErr = errors.Join(e.flushErr, err)
}
func (e *Engine) run() {
	defer close(e.done)
	for job := range e.jobs {
		if job.barrier != nil {
			job.barrier <- e.FlushError()
			continue
		}
		path := filepath.Join(e.cfg.Directory, fmt.Sprintf("%06d.idx", job.component.id))
		started := time.Now()
		table, err := e.flush(context.Background(), path, job.frozen, job.values, e.cfg.Flush)
		e.flushNanos.Add(uint64(time.Since(started)))
		if err != nil {
			e.setFlushError(fmt.Errorf("flush component %d: %w", job.component.id, err))
			job = flushJob{}
			continue
		}
		e.flushes.Add(1)
		e.disks = append(e.disks, table)
		job.component.current.Store(&published{view: table.Snapshot(), disk: true})
		job = flushJob{}
	}
}

// WaitFlush inserts a barrier after previously submitted components. It does not
// freeze the active partial component or prevent subsequent foreground writes.
func (e *Engine) WaitFlush(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	barrier, err := e.flushBarrierLocked(ctx)
	e.mu.Unlock()
	if err != nil {
		return err
	}

	select {
	case err := <-barrier:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) flushBarrierLocked(ctx context.Context) (<-chan error, error) {
	if e.closed {
		return nil, ErrClosed
	}
	barrier := make(chan error, 1)
	select {
	case e.jobs <- flushJob{barrier: barrier}:
		return barrier, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close drains full-component flushes, then closes files. Callers must stop
// readers first. A partial tail stays an in-memory component, not a frozen idx.
func (e *Engine) Close() error {
	e.closeOnce.Do(func() {
		e.mu.Lock()
		e.closed = true
		close(e.jobs)
		e.mu.Unlock()
		<-e.done
		e.closeErr = e.FlushError()
		for _, table := range e.disks {
			e.closeErr = errors.Join(e.closeErr, table.Close())
		}
		for _, file := range e.files {
			e.closeErr = errors.Join(e.closeErr, file.Close())
		}
		e.mu.Lock()
		e.active = nil
		e.activeComponent = nil
		e.activeValues = nil
		e.files = nil
		e.disks = nil
		e.current.Store(nil)
		e.frozen = nil
		e.mountains = nil
		e.mu.Unlock()
	})
	return e.closeErr
}

// Stats exposes pipeline counters, not process memory or physical device I/O.
type Stats struct {
	QueuedJobs, DiskComponents, FrozenMemoryComponents              int
	Flushes                                                         uint64
	MMRLeafHashes, MMRParentHashes, MMRRootHashes, EngineRootHashes uint64
	FlushTime, QueueWait                                            time.Duration
}

func (e *Engine) Stats() Stats {
	s := Stats{QueuedJobs: len(e.jobs), Flushes: e.flushes.Load(), FlushTime: time.Duration(e.flushNanos.Load()), QueueWait: time.Duration(e.queueNanos.Load())}
	if view := e.Snapshot(); view != nil {
		stats := view.mmr.Stats()
		s.MMRLeafHashes = stats.LeafHashes
		s.MMRParentHashes = stats.ParentHashes
		s.MMRRootHashes = stats.RootHashes
	}
	s.EngineRootHashes = e.engineHashes.Load()
	for _, c := range e.Components() {
		if c.OnDisk {
			s.DiskComponents++
		} else if c.View.Frozen() {
			s.FrozenMemoryComponents++
		}
	}
	return s
}
