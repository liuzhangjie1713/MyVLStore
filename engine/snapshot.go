package engine

import (
	"sort"

	"VLStore/internal/mmr"
	"VLStore/memtable"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

type frozenSlot struct {
	desc      Descriptor
	component *component
}

// Snapshot fixes the logical history. Frozen backends may change, but their
// descriptor is fixed; the active local snapshot is captured by value.
type Snapshot struct {
	state  State
	frozen []frozenSlot
	active memtable.Snapshot
	mmr    mmr.View
}

func (e *Engine) Snapshot() *Snapshot { return e.current.Load() }
func (e *Engine) State() State {
	if s := e.Snapshot(); s != nil {
		return s.state
	}
	return State{}
}
func (s *Snapshot) State() State  { return s.state }
func (s *Snapshot) Count() uint64 { return s.state.TotalRecords }
func (s *Snapshot) bounds(lo, hi model.Key) (uint64, uint64, error) {
	if lo.Compare(hi) > 0 {
		return 0, 0, ErrInvalidRange
	}
	a := sort.Search(len(s.frozen), func(i int) bool { return s.frozen[i].desc.MaxKey.Compare(lo) >= 0 })
	b := sort.Search(len(s.frozen), func(i int) bool { return s.frozen[i].desc.MinKey.Compare(hi) > 0 })
	return uint64(a), uint64(b), nil
}
func needsFrozen(state State, lo, hi model.Key) bool {
	return state.FrozenCount() > 0 && hi.Compare(state.MinKey) >= 0 && lo.Compare(state.FrozenMaxKey) <= 0
}
func needsActive(state State, lo, hi model.Key) bool {
	return state.ActiveState.RecordCount > 0 && hi.Compare(state.ActiveState.MinKey) >= 0 && lo.Compare(state.ActiveState.MaxKey) <= 0
}
func covered(lo, hi, min, max model.Key) bool { return lo.Compare(min) <= 0 && hi.Compare(max) >= 0 }
func clipped(lo, hi, min, max model.Key) (model.Key, model.Key) {
	if lo.Compare(min) < 0 {
		lo = min
	}
	if hi.Compare(max) > 0 {
		hi = max
	}
	return lo, hi
}
func localState(cp memtable.Checkpoint) (bmbtree.State, error) {
	switch cp := cp.(type) {
	case bmbtree.State:
		return cp, nil
	case *bmbtree.State:
		if cp != nil {
			return *cp, nil
		}
	}
	return bmbtree.State{}, badProof("expected BMB checkpoint")
}
func (s *Snapshot) frozenView(index uint64) (memtable.Snapshot, bmbtree.State, error) {
	if index >= uint64(len(s.frozen)) {
		return nil, bmbtree.State{}, badProof("component outside snapshot")
	}
	slot := s.frozen[index]
	view := slot.component.current.Load().view
	cp, err := localState(view.Checkpoint())
	if err != nil {
		return nil, cp, err
	}
	if descriptor(index, cp) != slot.desc {
		return nil, cp, badProof("backend changed component identity")
	}
	return view, cp, nil
}
func (s *Snapshot) Get(key model.Key) (model.Record, bool, error) {
	rows, err := s.Range(key, key)
	if err != nil {
		return model.Record{}, false, err
	}
	if len(rows) == 0 {
		return model.Record{}, false, nil
	}
	if len(rows) != 1 {
		return model.Record{}, false, badProof("duplicate point")
	}
	return rows[0], true, nil
}
func (s *Snapshot) Range(lo, hi model.Key) ([]model.Record, error) {
	a, b, err := s.bounds(lo, hi)
	if err != nil {
		return nil, err
	}
	out := make([]model.Record, 0)
	for i := a; i < b; i++ {
		view, cp, err := s.frozenView(i)
		if err != nil {
			return nil, err
		}
		l, h := clipped(lo, hi, cp.MinKey, cp.MaxKey)
		rows, err := view.Range(l, h)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	if needsActive(s.state, lo, hi) {
		a := s.state.ActiveState
		l, h := clipped(lo, hi, a.MinKey, a.MaxKey)
		rows, err := s.active.Range(l, h)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}
