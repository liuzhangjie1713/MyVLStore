package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"VLStore/component"
	"VLStore/disktable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

const datasetManifestName = "dataset.json"
const datasetVersion = 2

// The full frozen directory is implied by State and numbered file names.
// Only the active log needs an explicit end to exclude later unsaved appends.
type datasetManifest struct {
	Version         uint32
	State           State
	ActiveLogEnd    uint64
	IndexKind       string `json:",omitempty"`
	WriteBufferSize uint64 `json:",omitempty"` // build configuration; State already commits to the effective K
}

// Checkpoint pauses writes, drains Flushes and publishes the current durable
// boundary. Close also checkpoints automatically. NoSync remains experimental.
func (e *Engine) Checkpoint(ctx context.Context) (State, error) {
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
	return e.saveCheckpointLocked(ctx)
}

// The caller owns the writer and has already drained any background Flushes.
func (e *Engine) saveCheckpointLocked(ctx context.Context) (State, error) {
	if err := ctx.Err(); err != nil {
		return State{}, err
	}
	if !e.cfg.Flush.NoSync {
		if err := e.syncLogs(); err != nil {
			return State{}, err
		}
	}
	state := e.State()
	manifest := datasetManifest{Version: datasetVersion, State: state, ActiveLogEnd: e.activeValues.Size(), IndexKind: indexFactory(e.cfg.Index).Kind(), WriteBufferSize: e.cfg.WriteBufferSize}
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
	e.savedRoot = state.Root
	return state, nil
}

func readManifest(directory string) (datasetManifest, error) {
	f, err := os.Open(filepath.Join(directory, datasetManifestName))
	if err != nil {
		return datasetManifest{}, err
	}
	info, err := f.Stat()
	if err != nil || info.Size() > 64<<10 {
		f.Close()
		if err != nil {
			return datasetManifest{}, err
		}
		return datasetManifest{}, errors.New("dataset metadata too large")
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
		return datasetManifest{}, err
	}
	return manifest, nil
}

// restore authenticates the saved state before any tail recovery. Read-only
// opens fix this prefix even while a writer grows the logs beyond it.
func (e *Engine) restore(manifest datasetManifest) error {
	state := manifest.State
	if manifest.Version != datasetVersion && manifest.Version != 1 {
		return errors.New("unsupported dataset version")
	}
	if manifest.Version == 1 && !e.cfg.ReadOnly {
		return ErrLegacyReadOnly
	}
	if e.cfg.Algorithm != 0 && e.cfg.Algorithm != state.Algorithm {
		return errors.New("hash algorithm does not match the saved database")
	}
	e.cfg.Algorithm = state.Algorithm
	layout, err := bmbtree.MemoryLayoutForRecords(state.MaxCompRecords)
	if err != nil {
		return err
	}
	if layout.Size() > e.cfg.WriteBufferSize {
		return errors.New("write buffer size is smaller than the saved component layout")
	}
	e.layout = layout
	root := state.Root
	if e.cfg.ExpectedRoot != nil {
		root = *e.cfg.ExpectedRoot
	}
	factory := indexFactory(e.cfg.Index)
	kind := manifest.IndexKind
	if kind == "" {
		kind = "mmr" // legacy checkpoints never select implementation code
	}
	if kind != factory.Kind() {
		return errors.New("database index implementation mismatch")
	}
	e.index, e.verifier, err = newIndex(factory, state.Algorithm)
	if err != nil {
		return err
	}
	if err := state.validateWith(root, e.verifier); err != nil {
		return err
	}
	if e.cfg.BMBVersion != 0 && e.cfg.BMBVersion != state.ActiveState.Version {
		return errors.New("BMB checkpoint version does not match the saved database")
	}
	e.cfg.BMBVersion = state.ActiveState.Version
	if manifest.ActiveLogEnd < disktable.ValueFileHeaderBytes || state.ActiveState.RecordCount == 0 && manifest.ActiveLogEnd != disktable.ValueFileHeaderBytes {
		return model.ErrRecord
	}
	var lastKey model.Key
	var repairs []flushJob
	for i := uint64(0); i < state.FrozenCount(); i++ {
		base := filepath.Join(e.cfg.Directory, fmt.Sprintf("%06d", i+1))
		openValues := disktable.OpenReadOnlyValueFile
		if !e.cfg.ReadOnly {
			openValues = disktable.OpenExistingValueFile
		}
		values, err := openValues(base + ".vlog")
		if err != nil {
			return err
		}
		e.files = append(e.files, values)
		if values.Framed() != (manifest.Version == datasetVersion) {
			return disktable.ErrCorruptLog
		}
		table, err := disktable.OpenBMB(base+".idx", values, e.cfg.Flush.ReadOptions)
		if err != nil && e.cfg.ReadOnly {
			return err
		}
		var view component.Snapshot
		var frozen *bmbtree.View
		if err == nil {
			e.disks = append(e.disks, table)
			view = table.Snapshot()
		} else {
			tree, err := e.restoreTree(values, i+1, i*state.MaxCompRecords, values.Size(), state.MaxCompRecords)
			if err != nil {
				return err
			}
			view, frozen = tree.Snapshot(), tree.AcquireView()
		}
		cp, err := localState(view.Checkpoint())
		if err != nil {
			return err
		}
		desc, err := frozenDescriptor(i, cp, state)
		if err != nil {
			return err
		}
		if i > 0 && lastKey.Compare(desc.MinKey) >= 0 {
			return badProof("unordered saved components")
		}
		lastKey = desc.MaxKey
		c := &componentHandle{id: desc.ComponentID, start: desc.StartSeq}
		c.current.Store(&published{view: view, disk: frozen == nil})
		if frozen != nil {
			repairs = append(repairs, flushJob{component: c, frozen: frozen, values: values})
		}
		e.frozen = append(e.frozen, c)
		if err := e.index.Append(desc); err != nil {
			return err
		}
	}
	if e.index.Snapshot().State().Root != state.FrozenRoot {
		return badProof("saved component index root mismatch")
	}
	openValues := disktable.OpenReadOnlyValueFile
	if !e.cfg.ReadOnly {
		openValues = disktable.OpenExistingValueFile
	}
	values, err := openValues(filepath.Join(e.cfg.Directory, fmt.Sprintf("%06d.vlog", state.ActiveState.ComponentID)))
	if err != nil {
		return err
	}
	e.files = append(e.files, values)
	if values.Framed() != (manifest.Version == datasetVersion) {
		return disktable.ErrCorruptLog
	}
	memory := e.memoryConfig()
	e.active, err = bmbtree.NewWithVersion(state.ActiveState.ComponentID, state.ActiveState.StartSeq, memory, values, e.cfg.BMBVersion)
	if err != nil {
		return err
	}
	if err := restoreActive(e.active, values, manifest.ActiveLogEnd, state.ActiveState.RecordCount); err != nil {
		return err
	}
	if checkpointState(e.active.State(), e.index.Snapshot()) != state {
		return badProof("replayed database checkpoint mismatch")
	}
	e.activeValues = values
	e.activeComponent = &componentHandle{id: state.ActiveState.ComponentID, start: state.ActiveState.StartSeq}
	e.activeComponent.current.Store(&published{view: e.active.Snapshot()})
	e.lastKey, e.haveKey = state.MaxKey, state.TotalRecords > 0
	e.savedRoot = state.Root
	e.publish()
	// Only repair derived files after authenticating the complete saved state.
	for _, repair := range repairs {
		if err := e.recoverFrozen(repair); err != nil {
			return err
		}
	}
	return nil
}

// The prototype detects unfinished writes instead of deleting or adopting them.
func checkComponentFiles(directory string, activeID uint64, existing bool) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, datasetManifestName+".tmp-") {
			return fmt.Errorf("%w: %s", ErrUncommitted, name)
		}
		if !strings.HasSuffix(name, ".vlog") && !strings.Contains(name, ".idx") {
			continue
		}
		ext := filepath.Ext(name)
		id, parseErr := strconv.ParseUint(strings.TrimSuffix(name, ext), 10, 64)
		allowed := existing && parseErr == nil && id > 0 && name == fmt.Sprintf("%06d%s", id, ext)
		allowed = allowed && (ext == ".vlog" && id <= activeID || ext == ".idx" && id < activeID)
		if !allowed {
			return fmt.Errorf("%w: %s", ErrUncommitted, name)
		}
	}
	return nil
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
