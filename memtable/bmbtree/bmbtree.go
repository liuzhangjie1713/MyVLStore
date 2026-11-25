// Package bmbtree exposes the append-only BMB memory component. Its page codec,
// reader and proof algorithms are shared with disk tables in internal/bmb.
package bmbtree

import "VLStore/internal/bmb"

type Tree = bmb.Tree
type View = bmb.View
type Page = bmb.Page
type State = bmb.State
type Stats = bmb.Stats
type QueryStats = bmb.QueryStats
type LevelLayout = bmb.LevelLayout
type RangeProof = bmb.RangeProof
type ConsistencyProof = bmb.ConsistencyProof
type Verifier = bmb.Verifier
type Key = bmb.Key
type Digest = bmb.Digest
type Algorithm = bmb.Algorithm
type Record = bmb.Record
type RecordRef = bmb.RecordRef
type Entry = bmb.Entry
type RecordHeader = bmb.RecordHeader
type Config = bmb.Config
type MemoryLayout = bmb.MemoryLayout
type ValueStore = bmb.ValueStore
type MemoryValues = bmb.MemoryValues

const (
	Kind                       = bmb.Kind
	ProtocolVersion            = bmb.ProtocolVersion
	CompactTailVersion         = bmb.CompactTailVersion
	PointInclusionProofVersion = bmb.PointInclusionProofVersion
	PageBytes                  = bmb.PageBytes
	Capacity                   = bmb.Capacity
	MaxHeight                  = bmb.MaxHeight
	MaxRecords                 = bmb.MaxRecords
	SHA256                     = bmb.SHA256
	BLAKE3                     = bmb.BLAKE3
)

func New(componentID, startSeq uint64, cfg Config, values ValueStore) (*Tree, error) {
	return bmb.New(componentID, startSeq, cfg, values)
}
func NewWithVersion(componentID, startSeq uint64, cfg Config, values ValueStore, version uint8) (*Tree, error) {
	return bmb.NewWithVersion(componentID, startSeq, cfg, values, version)
}
func NewKey(timestamp, seq uint64) Key { return bmb.NewKey(timestamp, seq) }
func KeyFromUint64(value uint64) Key   { return bmb.KeyFromUint64(value) }
func DefaultConfig() Config            { return bmb.DefaultConfig() }
func MemoryLayoutForSize(size uint64) (MemoryLayout, error) {
	return bmb.MemoryLayoutForSize(size)
}
func MemoryLayoutForRecords(records uint64) (MemoryLayout, error) {
	return bmb.MemoryLayoutForRecords(records)
}
func VerifyGet(root Digest, state State, key Key, row Record, found bool, p RangeProof) error {
	return bmb.VerifyGet(root, state, key, row, found, p)
}
func VerifyRange(root Digest, state State, lo, hi Key, rows []Record, p RangeProof) error {
	return bmb.VerifyRange(root, state, lo, hi, rows, p)
}
func VerifyConsistency(oldRoot Digest, old State, nextRoot Digest, next State, p ConsistencyProof) error {
	return bmb.VerifyConsistency(oldRoot, old, nextRoot, next, p)
}

var (
	ErrFrozen       = bmb.ErrFrozen
	ErrCapacity     = bmb.ErrCapacity
	ErrOrder        = bmb.ErrOrder
	ErrNotFull      = bmb.ErrNotFull
	ErrProof        = bmb.ErrProof
	ErrInvalidRange = bmb.ErrInvalidRange
)

// ValidateState authenticates the native component descriptor independently.
func ValidateState(root Digest, state State) error { return bmb.ValidateState(root, state) }
