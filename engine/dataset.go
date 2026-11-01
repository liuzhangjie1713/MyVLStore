package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"VLStore/disktable"
	"VLStore/index"
	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

const datasetManifestName = "dataset.json"
const datasetVersion = 1

// The full frozen directory is implied by State and numbered file names.
// Only the active log needs an explicit end to exclude later unsaved appends.
type datasetManifest struct {
	Version      uint32
	State        State
	ActiveLogEnd uint64
	IndexKind    string `json:",omitempty"`
}

// DatasetOptions controls reads separately from how the dataset was built.
// ExpectedRoot, when supplied, must come from an independently accepted writer
// checkpoint. ReadOptions.ExpectedRoot is a component option and must be nil.
type DatasetOptions struct {
	Index        index.Factory // trusted implementation; nil selects MMR
	ReadOptions  disktable.BMBOptions
	ExpectedRoot *model.Digest
}

// Dataset owns read-only files and one reconstructed active memory index.
// Finish using its snapshots before Close. It has no append or Flush worker.
type Dataset struct {
	snapshot  *Snapshot
	values    []*disktable.ValueFile
	tables    []*disktable.BMBTable
	closeOnce sync.Once
	closeErr  error
}

func (d *Dataset) State() State        { return d.snapshot.State() }
func (d *Dataset) Snapshot() *Snapshot { return d.snapshot }
func (d *Dataset) Close() error {
	d.closeOnce.Do(func() {
		for _, table := range d.tables {
			d.closeErr = errors.Join(d.closeErr, table.Close())
		}
		for _, values := range d.values {
			d.closeErr = errors.Join(d.closeErr, values.Close())
		}
		d.tables, d.values = nil, nil
		d.snapshot = nil
	})
	return d.closeErr
}

// SaveDataset publishes a fixed experiment input, including a partial active
// component. It pauses writes, drains submitted Flushes, syncs the active log
// and atomically replaces dataset.json. NoSync retains its explicit experimental
// meaning. Later writes are excluded until another successful SaveDataset.
func (e *Engine) SaveDataset(ctx context.Context) (State, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return State{}, err
	}
	barrier, err := e.flushBarrierLocked(ctx)
	if err != nil {
		return State{}, err
	}
	select {
	case err := <-barrier:
		if err != nil {
			return State{}, err
		}
	case <-ctx.Done():
		return State{}, ctx.Err()
	}
	if !e.cfg.Flush.NoSync {
		if err := e.activeValues.Sync(); err != nil {
			return State{}, err
		}
	}
	state := e.State()
	manifest := datasetManifest{Version: datasetVersion, State: state, ActiveLogEnd: e.activeValues.Size(), IndexKind: indexFactory(e.cfg.Index).Kind()}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return State{}, err
	}
	tmp, err := os.CreateTemp(e.cfg.Directory, datasetManifestName+".tmp-*")
	if err != nil {
		return State{}, err
	}
	defer func() { tmp.Close(); os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		return State{}, err
	}
	if !e.cfg.Flush.NoSync {
		if err := tmp.Sync(); err != nil {
			return State{}, err
		}
	}
	if err := tmp.Close(); err != nil {
		return State{}, err
	}
	if err := ctx.Err(); err != nil {
		return State{}, err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(e.cfg.Directory, datasetManifestName)); err != nil {
		return State{}, err
	}
	if !e.cfg.Flush.NoSync {
		dir, err := os.Open(e.cfg.Directory)
		if err != nil {
			return State{}, err
		}
		err = dir.Sync()
		err = errors.Join(err, dir.Close())
		if err != nil {
			return State{}, err
		}
	}
	return state, nil
}

// OpenDataset opens a saved checkpoint, not the newest files in the directory.
// Frozen indexes are reused; only the active log prefix is replayed. A saved
// root and every reconstructed State field must match before publication.
func OpenDataset(directory string, opts DatasetOptions) (*Dataset, error) {
	if opts.ReadOptions.ExpectedRoot != nil || opts.ReadOptions.InternalCache > disktable.CacheNone {
		return nil, errors.New("invalid dataset read options")
	}
	f, err := os.Open(filepath.Join(directory, datasetManifestName))
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || info.Size() > 64<<10 {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("dataset metadata too large")
	}
	var manifest datasetManifest
	decoder := json.NewDecoder(io.LimitReader(f, 64<<10))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&manifest)
	if err == nil {
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			err = errors.New("trailing dataset metadata")
		}
	}
	f.Close()
	if err != nil {
		return nil, err
	}
	state := manifest.State
	if manifest.Version != datasetVersion {
		return nil, errors.New("unsupported dataset version")
	}
	root := state.Root
	if opts.ExpectedRoot != nil {
		root = *opts.ExpectedRoot
	}
	factory := indexFactory(opts.Index)
	kind := manifest.IndexKind
	// Legacy manifests used MMR implicitly. The manifest never selects code.
	if kind == "" {
		kind = "mmr"
	}
	if kind != factory.Kind() {
		return nil, errors.New("dataset index implementation mismatch")
	}
	directoryIndex, verifier, err := newIndex(factory, state.Algorithm)
	if err != nil {
		return nil, err
	}
	if err := state.validateWith(root, verifier); err != nil {
		return nil, err
	}
	if manifest.ActiveLogEnd < disktable.ValueFileHeaderBytes || state.ActiveState.RecordCount == 0 && manifest.ActiveLogEnd != disktable.ValueFileHeaderBytes {
		return nil, model.ErrRecord
	}

	d := &Dataset{}
	ok := false
	defer func() {
		if !ok {
			d.Close()
		}
	}()
	var frozen []*componentHandle
	var lastKey model.Key
	for i := uint64(0); i < state.FrozenCount(); i++ {
		base := filepath.Join(directory, fmt.Sprintf("%06d", i+1))
		values, err := disktable.OpenReadOnlyValueFile(base + ".vlog")
		if err != nil {
			return nil, err
		}
		d.values = append(d.values, values)
		table, err := disktable.OpenBMB(base+".idx", values, opts.ReadOptions)
		if err != nil {
			return nil, err
		}
		d.tables = append(d.tables, table)
		cp := table.State()
		desc, err := frozenDescriptor(i, cp, state)
		if err != nil {
			return nil, err
		}
		if i > 0 && lastKey.Compare(desc.MinKey) >= 0 {
			return nil, badProof("unordered saved components")
		}
		lastKey = desc.MaxKey
		c := &componentHandle{id: desc.ComponentID, start: desc.StartSeq}
		c.current.Store(&published{view: table.Snapshot(), disk: true})
		frozen = append(frozen, c)
		if err := directoryIndex.Append(desc); err != nil {
			return nil, err
		}
	}
	if directoryIndex.Snapshot().State().Root != state.FrozenRoot {
		return nil, badProof("saved component index root mismatch")
	}
	cfg := memtable.DefaultConfig()
	cfg.Algorithm, cfg.MaxRecords = state.Algorithm, state.MaxCompRecords
	var store memtable.ValueStore
	var values *disktable.ValueFile
	if state.ActiveState.RecordCount > 0 {
		values, err = disktable.OpenReadOnlyValueFile(filepath.Join(directory, fmt.Sprintf("%06d.vlog", state.ActiveState.ComponentID)))
		if err != nil {
			return nil, err
		}
		d.values = append(d.values, values)
		store = values
	}
	active, err := bmbtree.New(state.ActiveState.ComponentID, state.ActiveState.StartSeq, cfg, store)
	if err != nil {
		return nil, err
	}
	if values != nil {
		if err := restoreActive(active, values, manifest.ActiveLogEnd, state.ActiveState.RecordCount); err != nil {
			return nil, err
		}
	}
	rebuilt := checkpointState(active.State(), directoryIndex.Snapshot())
	if rebuilt != state {
		return nil, badProof("replayed dataset checkpoint mismatch")
	}
	d.snapshot = &Snapshot{state: rebuilt, frozen: frozen, active: active.Snapshot(), index: directoryIndex.Snapshot(), verifier: verifier}
	ok = true
	return d, nil
}

func restoreActive(tree *bmbtree.Tree, values *disktable.ValueFile, end, count uint64) error {
	var rows []model.Record
	var refs []model.RecordRef
	var seen, bytes uint64
	flush := func() error {
		if len(rows) == 0 {
			return nil
		}
		if err := tree.RestoreBatch(rows, refs); err != nil {
			return err
		}
		rows, refs = rows[:0], refs[:0]
		bytes = 0
		return nil
	}
	err := values.Scan(context.Background(), end, func(row model.Record, ref model.RecordRef) error {
		seen++
		if seen > count {
			return badProof("too many active records")
		}
		rows, refs = append(rows, row), append(refs, ref)
		bytes += ref.Size
		if len(rows) == 1024 || bytes >= disktable.ReadChunkBytes {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if seen != count {
		return badProof("wrong active record count")
	}
	return flush()
}
