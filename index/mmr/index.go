package mmr

import (
	"sort"

	"VLStore/component"
	"VLStore/index"
	"VLStore/model"
)

const Kind = "mmr"

// Factory selects the existing MMR commitment protocol.
type Factory struct{}

func (Factory) Kind() string                               { return Kind }
func (Factory) New(a model.Algorithm) (index.Index, error) { return New(a) }
func (Factory) Verifier() index.Verifier                   { return Verifier{} }

// Index owns the ordered component directory and its MMR commitment.
type Index struct {
	tree      *Tree
	directory []index.Descriptor
}

func New(a model.Algorithm) (*Index, error) {
	tree, err := NewTree(a)
	if err != nil {
		return nil, err
	}
	return &Index{tree: tree}, nil
}

func (t *Index) Append(d index.Descriptor) error {
	if d.Index != uint64(len(t.directory)) || d.RecordCount == 0 || d.MinKey.Compare(d.MaxKey) > 0 || d.StartSeq > ^uint64(0)-d.RecordCount {
		return index.ErrDescriptor
	}
	if n := len(t.directory); n > 0 {
		p := t.directory[n-1]
		if p.ComponentID == ^uint64(0) || d.ComponentID != p.ComponentID+1 || d.StartSeq != p.StartSeq+p.RecordCount || p.MaxKey.Compare(d.MinKey) >= 0 {
			return index.ErrDescriptor
		}
	}
	data := d.Encode()
	if err := t.tree.Append(Leaf(t.tree.view.algorithm, data[:])); err != nil {
		return err
	}
	t.directory = append(t.directory, d)
	return nil
}

type snapshot struct {
	view      View
	directory []index.Descriptor
}

func (t *Index) Snapshot() index.Snapshot {
	return &snapshot{t.tree.View(), t.directory[:len(t.directory):len(t.directory)]}
}
func (s *snapshot) State() index.State {
	return index.State{Algorithm: s.view.algorithm, Count: s.view.Count(), Root: s.view.Root()}
}

// Descriptor requires position < State().Count, as established by Bounds or State.
func (s *snapshot) Descriptor(position uint64) index.Descriptor { return s.directory[position] }
func (s *snapshot) Stats() index.Stats {
	st := s.view.Stats()
	return index.Stats{LeafHashes: st.LeafHashes, ParentHashes: st.ParentHashes, RootHashes: st.RootHashes}
}
func (s *snapshot) Bounds(lo, hi model.Key) (uint64, uint64, error) {
	if lo.Compare(hi) > 0 {
		return 0, 0, component.ErrInvalidRange
	}
	a := sort.Search(len(s.directory), func(i int) bool { return s.directory[i].MaxKey.Compare(lo) >= 0 })
	b := sort.Search(len(s.directory), func(i int) bool { return s.directory[i].MinKey.Compare(hi) > 0 })
	return uint64(a), uint64(b), nil
}

var _ index.Factory = Factory{}
var _ index.Index = (*Index)(nil)
var _ index.Snapshot = (*snapshot)(nil)
