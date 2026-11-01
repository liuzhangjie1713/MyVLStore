package mmr

import (
	"math/bits"

	"VLStore/index"
	"VLStore/model"
)

func proofData(parts ...[]model.Digest) index.Proof {
	n := 0
	for _, part := range parts {
		n += len(part)
	}
	p := index.Proof{Kind: Kind, Version: 1, Data: make([]byte, 0, n*32)}
	for _, part := range parts {
		for _, d := range part {
			p.Data = append(p.Data, d[:]...)
		}
	}
	return p
}
func hashes(p index.Proof) ([]model.Digest, error) {
	if p.Kind != Kind || p.Version != 1 || len(p.Data)%32 != 0 {
		return nil, index.ErrProof
	}
	out := make([]model.Digest, len(p.Data)/32)
	for i := range out {
		copy(out[i][:], p.Data[i*32:(i+1)*32])
	}
	return out, nil
}
func descriptorLeaf(a model.Algorithm, d index.Descriptor) model.Digest {
	data := d.Encode()
	return Leaf(a, data[:])
}
func (s *snapshot) ProveRange(first, end uint64) (index.Proof, error) {
	p := index.Proof{Kind: Kind, Version: 1}
	err := s.view.rangeHashes(first, end, func(d model.Digest) { p.Data = append(p.Data, d[:]...) })
	if err != nil {
		return index.Proof{}, err
	}
	return p, nil
}
func (s *snapshot) ProveExtension(old index.State, bridge index.Descriptor) (index.Proof, error) {
	next := s.State()
	if old.Algorithm != next.Algorithm || old.Count >= next.Count || bridge != s.Descriptor(old.Count) {
		return index.Proof{}, index.ErrProof
	}
	peaks, err := s.view.BlockHashes(0, old.Count)
	if err != nil {
		return index.Proof{}, err
	}
	root, err := Root(old.Algorithm, old.Count, peaks)
	if err != nil || root != old.Root {
		return index.Proof{}, index.ErrProof
	}
	suffix, err := s.view.BlockHashes(old.Count+1, next.Count)
	if err != nil {
		return index.Proof{}, err
	}
	return proofData(peaks, suffix), nil
}

// Verifier holds no server-side directory, tree or file handles.
type Verifier struct{}

func (Verifier) EmptyRoot(a model.Algorithm) (model.Digest, error) { return Root(a, 0, nil) }
func (Verifier) VerifyRange(state index.State, first, end uint64, descriptors []index.Descriptor, proof index.Proof) error {
	if proof.Kind != Kind || proof.Version != 1 || len(proof.Data)%32 != 0 {
		return index.ErrProof
	}
	for i, d := range descriptors {
		if d.Index != first+uint64(i) {
			return index.ErrProof
		}
	}
	return verifyRange(state.Algorithm, state.Count, first, end, len(descriptors), len(proof.Data)/32,
		func(i int) model.Digest { return descriptorLeaf(state.Algorithm, descriptors[i]) },
		func(i int) (d model.Digest) { copy(d[:], proof.Data[i*32:(i+1)*32]); return }, state.Root)
}
func (Verifier) VerifyExtension(old, next index.State, bridge index.Descriptor, proof index.Proof) error {
	if old.Algorithm != next.Algorithm || bridge.Index != old.Count {
		return index.ErrProof
	}
	h, err := hashes(proof)
	if err != nil {
		return err
	}
	n := bits.OnesCount64(old.Count)
	if len(h) < n {
		return index.ErrProof
	}
	return Extend(old.Algorithm, old.Count, next.Count, h[:n], old.Root, descriptorLeaf(old.Algorithm, bridge), h[n:], next.Root)
}

var _ index.Verifier = Verifier{}
