// Package engine combines storage components with a replaceable component index,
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

	"VLStore/component"
	"VLStore/disktable"
	"VLStore/index"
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
	Index      index.Factory // nil selects MMR; also supply its verifier to remote clients
}

func DefaultConfig(directory string) Config {
	return Config{Directory: directory, Memory: memtable.DefaultConfig(), QueueDepth: 2}
}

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
	active                          *bmbtree.Tree
	activeComponent                 *componentHandle
	activeValues                    *disktable.ValueFile
	current                         atomic.Pointer[Snapshot]
	frozen                          []*componentHandle
	index                           index.Index
	verifier                        index.Verifier
	appendErr                       error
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

// Open starts a fresh experiment directory. OpenDataset reads a saved dataset.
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
	directory, verifier, err := newIndex(cfg.Index, cfg.Memory.Algorithm)
	if err != nil {
		values.Close()
		os.Remove(filepath.Join(cfg.Directory, "000001.vlog"))
		return nil, err
	}
	e.active, e.activeComponent, e.activeValues = tree, c, values
	e.files = append(e.files, values)
	e.index, e.verifier = directory, verifier
	e.publish()
	go e.run()
	return e, nil
}

func (e *Engine) prepare(id, start uint64) (*bmbtree.Tree, *componentHandle, *disktable.ValueFile, error) {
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
	c := &componentHandle{id: id, start: start}
	c.current.Store(&published{view: tree.Snapshot()})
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

// Close drains full-component flushes, then closes files. Callers must stop
// readers first. A partial tail stays an in-memory component, not a frozen idx.
func (e *Engine) Close() error {
	e.closeOnce.Do(func() {
		e.mu.Lock()
		e.closed = true
		close(e.jobs)
		e.mu.Unlock()
		<-e.done
		e.closeErr = errors.Join(e.FlushError(), e.appendErr)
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
		e.index = nil
		e.mu.Unlock()
	})
	return e.closeErr
}

// Stats exposes pipeline counters, not process memory or physical device I/O.
type Stats struct {
	Index                                                           index.Stats // implementation-independent commitment counters
	QueuedJobs, DiskComponents, FrozenMemoryComponents              int
	Flushes                                                         uint64
	MMRLeafHashes, MMRParentHashes, MMRRootHashes, EngineRootHashes uint64
	FlushTime, QueueWait                                            time.Duration
}

func (e *Engine) Stats() Stats {
	s := Stats{QueuedJobs: len(e.jobs), Flushes: e.flushes.Load(), FlushTime: time.Duration(e.flushNanos.Load()), QueueWait: time.Duration(e.queueNanos.Load())}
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
