package engine

import (
	"encoding/binary"
	"fmt"

	"VLStore/component"
	"VLStore/index"
	"VLStore/internal/digest"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

var ErrProof = component.ErrProof
var ErrInvalidRange = component.ErrInvalidRange

func badProof(message string) error { return fmt.Errorf("%w: %s", ErrProof, message) }

// State is a value-only global checkpoint. Its active component is BMB in this
// research prototype; no backend pointers or verifier registry are serialized.
type State struct {
	Algorithm                    model.Algorithm
	MaxCompRecords, TotalRecords uint64
	MinKey, FrozenMaxKey, MaxKey model.Key
	FrozenRoot                   model.Digest
	ActiveState                  bmbtree.State
	Root                         model.Digest
}

func (s State) FrozenCount() uint64 {
	if s.MaxCompRecords == 0 {
		return 0
	}
	return s.TotalRecords / s.MaxCompRecords
}
func (s State) Count() uint64 { return s.TotalRecords }
func (s State) hash() model.Digest {
	var data [146]byte
	off := copy(data[:], "VLStore/Engine/v1")
	data[off] = byte(s.Algorithm)
	off++
	for _, n := range []uint64{s.MaxCompRecords, s.TotalRecords} {
		binary.BigEndian.PutUint64(data[off:off+8], n)
		off += 8
	}
	for _, k := range []model.Key{s.MinKey, s.FrozenMaxKey, s.MaxKey} {
		off += copy(data[off:], k[:])
	}
	off += copy(data[off:], s.FrozenRoot[:])
	copy(data[off:], s.ActiveState.Root[:])
	return digest.Sum(s.Algorithm, data[:])
}
func (s State) validate(root model.Digest) error { return s.validateWith(root, defaultIndexVerifier()) }
func (s State) indexState() index.State {
	return index.State{Algorithm: s.Algorithm, Count: s.FrozenCount(), Root: s.FrozenRoot}
}
func (s State) validateWith(root model.Digest, verifier index.Verifier) error {
	k := s.MaxCompRecords
	if !digest.Valid(s.Algorithm) || k == 0 || k > bmbtree.MaxRecords || k%bmbtree.Capacity != 0 {
		return badProof("invalid global configuration")
	}
	if s.Root != root || s.hash() != root {
		return badProof("global checkpoint root mismatch")
	}
	c, r := s.TotalRecords/k, s.TotalRecords%k
	a := s.ActiveState
	if err := bmbtree.ValidateState(a.Root, a); err != nil {
		return err
	}
	if a.Algorithm != s.Algorithm || a.MaxRecords != k || a.ComponentID != c+1 || a.StartSeq != c*k || a.RecordCount != r || a.StartSeq > ^uint64(0)-k {
		return badProof("active identity or count mismatch")
	}
	if s.TotalRecords == 0 && (s.MinKey != (model.Key{}) || s.MaxKey != (model.Key{})) {
		return badProof("noncanonical empty bounds")
	}
	if c == 0 {
		empty, err := verifier.EmptyRoot(s.Algorithm)
		if err != nil {
			return err
		}
		if s.FrozenRoot != empty || s.FrozenMaxKey != (model.Key{}) || s.MinKey != a.MinKey || s.MaxKey != a.MaxKey {
			return badProof("invalid unfrozen bounds")
		}
	} else {
		if s.MinKey.Compare(s.FrozenMaxKey) > 0 {
			return badProof("invalid frozen bounds")
		}
		if r == 0 {
			if s.MaxKey != s.FrozenMaxKey {
				return badProof("invalid full boundary")
			}
		} else if s.FrozenMaxKey.Compare(a.MinKey) >= 0 || s.MaxKey != a.MaxKey {
			return badProof("unordered active boundary")
		}
	}
	return nil
}

// Descriptor is the shared component-index payload.
type Descriptor = index.Descriptor

func validateDescriptor(d Descriptor, position uint64, s State) error {
	if position >= s.FrozenCount() || d.Index != position || d.ComponentID != position+1 || d.StartSeq != position*s.MaxCompRecords || d.RecordCount != s.MaxCompRecords || d.MinKey.Compare(d.MaxKey) >= 0 {
		return badProof("invalid frozen descriptor")
	}
	if position == 0 && d.MinKey != s.MinKey || position+1 == s.FrozenCount() && d.MaxKey != s.FrozenMaxKey {
		return badProof("global/frozen boundary mismatch")
	}
	return nil
}
func descriptor(index uint64, cp bmbtree.State) Descriptor {
	return Descriptor{Index: index, ComponentID: cp.ComponentID, StartSeq: cp.StartSeq, RecordCount: cp.RecordCount, MinKey: cp.MinKey, MaxKey: cp.MaxKey, Root: cp.Root}
}
func frozenDescriptor(index uint64, cp bmbtree.State, s State) (Descriptor, error) {
	if err := bmbtree.ValidateState(cp.Root, cp); err != nil {
		return Descriptor{}, err
	}
	d := descriptor(index, cp)
	if err := validateDescriptor(d, index, s); err != nil {
		return Descriptor{}, err
	}
	if cp.MaxRecords != s.MaxCompRecords || cp.Algorithm != s.Algorithm || cp.Version != s.ActiveState.Version {
		return Descriptor{}, badProof("component configuration mismatch")
	}
	return d, nil
}
