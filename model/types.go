// Package model defines the storage engine's shared data types and record codec.
// It does not depend on an index implementation, file format or storage API.
package model

import (
	"bytes"
	"encoding/binary"
)

type Key [16]byte

func NewKey(timestamp, seq uint64) (k Key) {
	binary.BigEndian.PutUint64(k[:8], timestamp)
	binary.BigEndian.PutUint64(k[8:], seq)
	return
}

func KeyFromUint64(v uint64) Key    { return NewKey(0, v) }
func (k Key) Compare(other Key) int { return bytes.Compare(k[:], other[:]) }

// Value is a variable-length record body. Memtable writes copy caller-owned
// bytes before returning; reads return bytes owned by the caller.
type Value = []byte

type Digest [32]byte

// Algorithm identifiers are part of versioned checkpoint encodings.
type Algorithm uint8

const (
	SHA256 Algorithm = 1
	BLAKE3 Algorithm = 2
)

type Record struct {
	Key   Key
	Value Value
}

// RecordRef addresses a complete [Key | ValueLength | Value] record.
// Size includes the 20-byte record header. Neither field is a commitment:
// authenticated indexes commit Key and H(Value), independently of placement.
type RecordRef struct {
	Offset uint64
	Size   uint64
}

type Entry struct {
	Key       Key
	ValueHash Digest
	Ref       RecordRef
}

type RecordHeader struct {
	Key       Key
	ValueHash Digest
}
