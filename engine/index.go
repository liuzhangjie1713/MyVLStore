package engine

import (
	"errors"

	"VLStore/index"
	"VLStore/index/mmr"
	"VLStore/model"
)

const globalProofVersion = 2

// Concrete selection stays at construction; operational code uses index contracts.
func indexFactory(factory index.Factory) index.Factory {
	if factory == nil {
		return mmr.Factory{}
	}
	return factory
}
func defaultIndexVerifier() index.Verifier { return mmr.Verifier{} }

// Verifier uses a trusted implementation selected by the application. Its zero
// value verifies the existing MMR protocol. Proof contents cannot select Index.
type Verifier struct{ Index index.Verifier }

func (v Verifier) indexVerifier() index.Verifier {
	if v.Index == nil {
		return defaultIndexVerifier()
	}
	return v.Index
}

// Validate the new index and its verifier before publishing an initial checkpoint.
func newIndex(factory index.Factory, algorithm model.Algorithm) (index.Index, index.Verifier, error) {
	factory = indexFactory(factory)
	verifier := factory.Verifier()
	if factory.Kind() == "" || verifier == nil {
		return nil, nil, errors.New("invalid component index factory")
	}
	tree, err := factory.New(algorithm)
	if err != nil {
		return nil, nil, err
	}
	if tree == nil {
		return nil, nil, errors.New("nil component index")
	}
	root, err := verifier.EmptyRoot(algorithm)
	if err != nil {
		return nil, nil, err
	}
	if tree.Snapshot().State() != (index.State{Algorithm: algorithm, Root: root}) {
		return nil, nil, errors.New("component index must start empty and match its verifier")
	}
	return tree, verifier, nil
}
