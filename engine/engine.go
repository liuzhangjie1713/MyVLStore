// Package engine combines storage components with a replaceable component index,
// global checkpoints and independently verifiable cross-component proofs.
package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"VLStore/component"
	"VLStore/disktable"
	"VLStore/index"
	"VLStore/internal/bmb"
	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

var (
	ErrClosed         = errors.New("engine is closed")
	ErrReadOnly       = errors.New("engine is read-only")
	ErrLocked         = errors.New("database already has a writer")
	ErrUncommitted    = errors.New("database contains files or log data beyond its checkpoint")
	ErrLegacyReadOnly = errors.New("legacy databases support read-only opens; rebuild to enable atomic writes")
)

type published struct {
	view component.Snapshot
	disk bool
}
type componentHandle struct {
	id, start uint64
	current   atomic.Pointer[published]
}
type flushJob struct {
	component *componentHandle
	frozen    *bmbtree.View
	values    *disktable.ValueFile
	barrier   chan error
}
type flushFunc func(context.Context, string, *bmbtree.View, *disktable.ValueFile, disktable.FlushOptions) (*disktable.BMBTable, error)

type Engine struct {
	mu                              sync.Mutex
	cfg                             Config
	layout                          bmbtree.MemoryLayout
	lock                            *os.File
	savedRoot                       model.Digest
	active                          *bmbtree.Tree
	activeComponent                 *componentHandle
	activeValues                    *disktable.ValueFile
	current                         atomic.Pointer[Snapshot]
	frozen                          []*componentHandle
	index                           index.Index
	verifier                        index.Verifier
	appendErr                       error
	preparedWrite                   bmb.PreparedBatch
	fragmentScratch                 disktable.FragmentScratch
	dirtyLogs                       map[*disktable.ValueFile]bool
	directoryDirty                  bool
	engineHashes                    atomic.Uint64
	batchFragments                  atomic.Uint64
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

// Open creates or reopens a database. A writer restores its saved checkpoint,
// then recovers complete log batches and removes the incomplete suffix.
func Open(cfg Config) (_ *Engine, err error) {
	layout, err := bmbtree.MemoryLayoutForSize(cfg.WriteBufferSize)
	if err != nil {
		return nil, err
	}
	algorithm := cfg.Algorithm
	if algorithm == 0 {
		algorithm = model.SHA256
	}
	memory := memtable.Config{Algorithm: algorithm, MaxRecords: layout.MaxRecords, ValueHashWorkers: cfg.ValueHashWorkers}
	if err := memory.Validate(); err != nil {
		return nil, err
	}
	if cfg.Directory == "" || cfg.FlushQueueDepth < 1 || cfg.WriteOptimizations & ^AllWriteOptimizations != 0 {
		return nil, errors.New("invalid engine configuration")
	}
	if cfg.BMBVersion != 0 && cfg.BMBVersion != bmbtree.ProtocolVersion && cfg.BMBVersion != bmbtree.CompactTailVersion {
		return nil, errors.New("unsupported BMB checkpoint version")
	}
	cfg.Flush.ReadOptions, err = budgetReadOptions(cfg.ReadCacheSize, cfg.Flush.ReadOptions)
	if err != nil {
		return nil, err
	}
	e := &Engine{cfg: cfg, layout: layout, done: make(chan struct{}), flush: disktable.FlushBMB, dirtyLogs: make(map[*disktable.ValueFile]bool)}
	opened := false
	defer func() {
		if !opened {
			err = errors.Join(err, e.closeFiles())
		}
	}()
	if cfg.CreateIfMissing && !cfg.ReadOnly {
		if err := createDirectory(cfg.Directory, !cfg.Flush.NoSync); err != nil {
			return nil, err
		}
	}
	if !cfg.ReadOnly {
		e.lock, err = lockDirectory(cfg.Directory)
		if err != nil {
			return nil, err
		}
	}
	manifest, err := readManifest(cfg.Directory)
	if err == nil {
		if cfg.ErrorIfExists {
			return nil, fmt.Errorf("database exists: %w", os.ErrExist)
		}
		if err := e.restore(manifest); err != nil {
			return nil, err
		}
		if !cfg.ReadOnly {
			if err := e.recoverTail(manifest); err != nil {
				return nil, err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	} else {
		if !cfg.CreateIfMissing || cfg.ReadOnly {
			return nil, fmt.Errorf("database checkpoint is missing: %w", os.ErrNotExist)
		}
		if cfg.ExpectedRoot != nil {
			return nil, errors.New("ExpectedRoot requires an existing database")
		}
		if err := checkComponentFiles(cfg.Directory, 0, false); err != nil {
			return nil, err
		}
		e.cfg.Algorithm = algorithm
		if e.cfg.BMBVersion == 0 {
			e.cfg.BMBVersion = bmbtree.ProtocolVersion
		}
		e.index, e.verifier, err = newIndex(cfg.Index, algorithm)
		if err != nil {
			return nil, err
		}
		e.active, e.activeComponent, e.activeValues, err = e.prepare(1, 0)
		if err != nil {
			return nil, err
		}
		e.files = append(e.files, e.activeValues)
		e.publish()
		if _, err := e.saveCheckpointLocked(context.Background()); err != nil {
			return nil, err
		}
	}
	if cfg.ReadOnly {
		close(e.done)
	} else {
		e.jobs = make(chan flushJob, cfg.FlushQueueDepth)
		go e.run()
	}
	opened = true
	return e, nil
}

func (e *Engine) prepare(id, start uint64) (*bmbtree.Tree, *componentHandle, *disktable.ValueFile, error) {
	path := filepath.Join(e.cfg.Directory, fmt.Sprintf("%06d.vlog", id))
	values, err := disktable.CreateBatchValueFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	memory := e.memoryConfig()
	tree, err := bmbtree.NewWithVersion(id, start, memory, values, e.cfg.BMBVersion)
	if err != nil {
		values.Close()
		os.Remove(path)
		return nil, nil, nil, err
	}
	c := &componentHandle{id: id, start: start}
	c.current.Store(&published{view: tree.Snapshot()})
	e.dirtyLogs[values] = true
	e.directoryDirty = true
	return tree, c, values, nil
}
func (e *Engine) publish() {
	active := e.active.Snapshot()
	cp := e.active.State()
	view := e.index.Snapshot()
	state := checkpointState(cp, view)
	e.engineHashes.Add(1)
	e.current.Store(&Snapshot{state: state, frozen: e.frozen, active: active, index: view, verifier: e.verifier})
}

// checkpointState builds the same logical checkpoint for a running engine and
// a reopened dataset, independently of the physical component backends.
func checkpointState(cp bmbtree.State, view index.Snapshot) State {
	indexed := view.State()
	state := State{Algorithm: cp.Algorithm, MaxCompRecords: cp.MaxRecords, TotalRecords: indexed.Count*cp.MaxRecords + cp.RecordCount, FrozenRoot: indexed.Root, ActiveState: cp, MinKey: cp.MinKey, MaxKey: cp.MaxKey}
	if indexed.Count > 0 {
		state.MinKey = view.Descriptor(0).MinKey
		state.FrozenMaxKey = view.Descriptor(indexed.Count - 1).MaxKey
		if cp.RecordCount == 0 {
			state.MaxKey = state.FrozenMaxKey
		}
	}
	state.Root = state.hash()
	return state
}

type ComponentSnapshot struct {
	ID, StartSeq uint64
	OnDisk       bool
	View         component.Snapshot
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
	for _, handle := range s.frozen {
		p := handle.current.Load()
		out = append(out, ComponentSnapshot{ID: handle.id, StartSeq: handle.start, OnDisk: p.disk, View: p.view})
	}
	out = append(out, ComponentSnapshot{ID: s.state.ActiveState.ComponentID, StartSeq: s.state.ActiveState.StartSeq, View: s.active})
	return out
}

// Close stops writes, drains Flushes and saves the latest checkpoint before
// closing files and releasing the writer lock. Callers must stop readers first.
func (e *Engine) Close() error {
	e.closeOnce.Do(func() {
		e.mu.Lock()
		e.closed = true
		if !e.cfg.ReadOnly {
			close(e.jobs)
		}
		e.mu.Unlock()
		<-e.done
		e.closeErr = errors.Join(e.FlushError(), e.appendErr)
		if !e.cfg.ReadOnly && e.closeErr == nil {
			if e.State().Root != e.savedRoot {
				_, e.closeErr = e.saveCheckpointLocked(context.Background())
			} else if !e.cfg.Flush.NoSync {
				e.closeErr = e.activeValues.Sync()
			}
		}
		e.closeErr = errors.Join(e.closeErr, e.closeFiles())
		e.mu.Lock()
		e.preparedWrite = bmb.PreparedBatch{}
		e.fragmentScratch = disktable.FragmentScratch{}
		e.active = nil
		e.activeComponent = nil
		e.activeValues = nil
		e.files = nil
		clear(e.dirtyLogs)
		e.disks = nil
		e.current.Store(nil)
		e.frozen = nil
		e.index = nil
		e.mu.Unlock()
	})
	return e.closeErr
}

// Opening failures use this directly so partially restored state is never saved.
func (e *Engine) closeFiles() error {
	var err error
	for _, table := range e.disks {
		err = errors.Join(err, table.Close())
	}
	for _, file := range e.files {
		err = errors.Join(err, file.Close())
	}
	if e.lock != nil {
		err = errors.Join(err, e.lock.Close())
		e.lock = nil
	}
	return err
}

// Stats exposes pipeline counters, not process memory or physical device I/O.
type Stats struct {
	WriteBufferSize, ReadCacheSize, ReadCacheUsed                   uint64
	FlushQueueDepth                                                 int
	ComponentMemory                                                 bmbtree.MemoryLayout
	Index                                                           index.Stats // implementation-independent commitment counters
	QueuedJobs, DiskComponents, FrozenMemoryComponents              int
	Flushes                                                         uint64
	BatchFragments                                                  uint64 // physical fragments written by this process
	MMRLeafHashes, MMRParentHashes, MMRRootHashes, EngineRootHashes uint64
	FlushTime, QueueWait                                            time.Duration
}

func (e *Engine) Stats() Stats {
	s := Stats{
		WriteBufferSize: e.cfg.WriteBufferSize, ReadCacheSize: e.cfg.ReadCacheSize,
		ReadCacheUsed:   uint64(e.cfg.Flush.ReadOptions.Cache.Bytes()),
		FlushQueueDepth: e.cfg.FlushQueueDepth, ComponentMemory: e.layout,
		QueuedJobs: len(e.jobs), Flushes: e.flushes.Load(),
		BatchFragments: e.batchFragments.Load(),
		FlushTime:      time.Duration(e.flushNanos.Load()), QueueWait: time.Duration(e.queueNanos.Load()),
	}
	if view := e.Snapshot(); view != nil {
		stats := view.index.Stats()
		s.Index = stats
		// Retained for API compatibility with existing MMR experiments.
		if indexFactory(e.cfg.Index).Kind() == "mmr" {
			s.MMRLeafHashes = stats.LeafHashes
			s.MMRParentHashes = stats.ParentHashes
			s.MMRRootHashes = stats.RootHashes
		}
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
