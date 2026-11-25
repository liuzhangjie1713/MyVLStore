package main

import (
	"encoding/binary"
	"errors"

	"VLStore/engine"
	"VLStore/index"
	"VLStore/memtable/bmbtree"
	"VLStore/model"
)

// vlbench response v1: u32 length, VLPQ, version, found, global State,
// optional complete record, u32 proof length, complete engine RangeProof.
// All integers are big endian. Every response carries the 307-byte global State.
const globalStateWireBytes = 307

var errWire = errors.New("invalid vlbench response")

type wireEncoder struct{ data []byte }

func (e *wireEncoder) u8(n uint8)   { e.data = append(e.data, n) }
func (e *wireEncoder) u32(n uint32) { e.data = binary.BigEndian.AppendUint32(e.data, n) }
func (e *wireEncoder) u64(n uint64) { e.data = binary.BigEndian.AppendUint64(e.data, n) }
func (e *wireEncoder) raw(b []byte) { e.data = append(e.data, b...) }
func (e *wireEncoder) flag(v bool) {
	if v {
		e.u8(1)
	} else {
		e.u8(0)
	}
}
func (e *wireEncoder) blob(b []byte) { e.u32(uint32(len(b))); e.raw(b) }
func (e *wireEncoder) localState(s bmbtree.State) {
	e.u8(s.Version)
	e.u8(uint8(s.Algorithm))
	e.u64(s.MaxRecords)
	e.u64(s.ComponentID)
	e.u64(s.StartSeq)
	e.u64(s.RecordCount)
	e.raw(s.MinKey[:])
	e.raw(s.MainMaxKey[:])
	e.raw(s.MaxKey[:])
	e.raw(s.MainRoot[:])
	e.raw(s.BufferRoot[:])
	e.raw(s.Root[:])
}
func (e *wireEncoder) globalState(s engine.State) {
	e.u8(uint8(s.Algorithm))
	e.u64(s.MaxCompRecords)
	e.u64(s.TotalRecords)
	e.raw(s.MinKey[:])
	e.raw(s.FrozenMaxKey[:])
	e.raw(s.MaxKey[:])
	e.raw(s.FrozenRoot[:])
	e.localState(s.ActiveState)
	e.raw(s.Root[:])
}
func (e *wireEncoder) frozenBoundary(d *engine.FrozenBoundary) {
	e.flag(d != nil)
	if d != nil {
		e.raw(d.MinKey[:])
		e.raw(d.MaxKey[:])
		e.raw(d.Root[:])
	}
}
func (e *wireEncoder) header(h *model.RecordHeader) {
	e.flag(h != nil)
	if h != nil {
		e.raw(h.Key[:])
		e.raw(h.ValueHash[:])
	}
}
func (e *wireEncoder) witness(w engine.ResultWitness) {
	e.u64(w.RowCount)
	e.flag(w.Proof != nil)
	if w.Proof == nil {
		return
	}
	p := w.Proof
	e.u8(p.Version)
	e.u64(p.Start)
	e.header(p.Before)
	e.header(p.After)
	e.u32(uint32(len(p.Hashes)))
	for _, h := range p.Hashes {
		e.raw(h[:])
	}
	e.u32(uint32(len(p.Keys)))
	for _, k := range p.Keys {
		e.raw(k[:])
	}
}
func (e *wireEncoder) proof(p engine.RangeProof) {
	e.u8(p.Version)
	e.flag(p.Frozen != nil)
	if f := p.Frozen; f != nil {
		e.u64(f.First)
		e.u64(f.End)
		e.frozenBoundary(f.Before)
		e.frozenBoundary(f.After)
		e.u32(uint32(len(f.Parts)))
		for _, part := range f.Parts {
			e.raw(part.MainRoot[:])
			e.flag(part.Partial != nil)
			if partial := part.Partial; partial != nil {
				e.raw(partial.MinKey[:])
				e.raw(partial.MaxKey[:])
				e.witness(partial.Result)
			}
		}
		e.blob([]byte(f.Index.Kind))
		e.u8(f.Index.Version)
		e.blob(f.Index.Data)
	}
	e.flag(p.Active != nil)
	if p.Active != nil {
		e.witness(*p.Active)
	}
}

func encodePoint(state engine.State, row model.Record, found bool, proof engine.RangeProof) ([]byte, int, error) {
	if !found && (row.Key != (model.Key{}) || len(row.Value) != 0) {
		return nil, 0, errWire
	}
	e := wireEncoder{data: make([]byte, 0, 400+len(row.Value)+proof.PayloadBytes()+64)}
	e.u32(0)
	e.raw([]byte("VLPQ"))
	e.u8(1)
	e.flag(found)
	e.globalState(state)
	if found {
		e.raw(row.Key[:])
		e.blob(row.Value)
	}
	lengthOffset := len(e.data)
	e.u32(0)
	proofOffset := len(e.data)
	e.proof(proof)
	proofBytes := len(e.data) - proofOffset
	binary.BigEndian.PutUint32(e.data[lengthOffset:], uint32(proofBytes))
	binary.BigEndian.PutUint32(e.data, uint32(len(e.data)-4))
	return e.data, proofBytes, nil
}

type pointResponse struct {
	State engine.State
	Row   model.Record
	Found bool
	Proof engine.RangeProof
}

type wireDecoder struct {
	data []byte
	err  error
}

func (d *wireDecoder) take(n int) []byte {
	if d.err != nil || n < 0 || n > len(d.data) {
		d.err = errWire
		return nil
	}
	b := d.data[:n]
	d.data = d.data[n:]
	return b
}
func (d *wireDecoder) u8() uint8 {
	b := d.take(1)
	if len(b) != 1 {
		return 0
	}
	return b[0]
}
func (d *wireDecoder) u32() uint32 {
	b := d.take(4)
	if len(b) != 4 {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}
func (d *wireDecoder) u64() uint64 {
	b := d.take(8)
	if len(b) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}
func (d *wireDecoder) flag() bool {
	v := d.u8()
	if v > 1 {
		d.err = errWire
	}
	return v == 1
}
func (d *wireDecoder) blob() []byte { n := d.u32(); return d.take(int(n)) }
func (d *wireDecoder) count(width int) int {
	n := d.u32()
	if uint64(n) > uint64(len(d.data)/width) {
		d.err = errWire
		return 0
	}
	return int(n)
}
func (d *wireDecoder) key() (k model.Key)       { copy(k[:], d.take(16)); return }
func (d *wireDecoder) digest() (h model.Digest) { copy(h[:], d.take(32)); return }
func (d *wireDecoder) localState() bmbtree.State {
	return bmbtree.State{Version: d.u8(), Algorithm: model.Algorithm(d.u8()),
		MaxRecords: d.u64(), ComponentID: d.u64(), StartSeq: d.u64(), RecordCount: d.u64(),
		MinKey: d.key(), MainMaxKey: d.key(), MaxKey: d.key(),
		MainRoot: d.digest(), BufferRoot: d.digest(), Root: d.digest()}
}
func (d *wireDecoder) globalState() engine.State {
	return engine.State{Algorithm: model.Algorithm(d.u8()), MaxCompRecords: d.u64(), TotalRecords: d.u64(),
		MinKey: d.key(), FrozenMaxKey: d.key(), MaxKey: d.key(), FrozenRoot: d.digest(),
		ActiveState: d.localState(), Root: d.digest()}
}
func (d *wireDecoder) frozenBoundary() *engine.FrozenBoundary {
	if !d.flag() {
		return nil
	}
	return &engine.FrozenBoundary{MinKey: d.key(), MaxKey: d.key(), Root: d.digest()}
}
func (d *wireDecoder) header() *model.RecordHeader {
	if !d.flag() {
		return nil
	}
	return &model.RecordHeader{Key: d.key(), ValueHash: d.digest()}
}
func (d *wireDecoder) witness() engine.ResultWitness {
	w := engine.ResultWitness{RowCount: d.u64()}
	if !d.flag() {
		return w
	}
	p := &bmbtree.RangeProof{Version: d.u8(), Start: d.u64(), Before: d.header(), After: d.header()}
	n := d.count(32)
	p.Hashes = make([]model.Digest, n)
	for i := range p.Hashes {
		p.Hashes[i] = d.digest()
	}
	n = d.count(16)
	p.Keys = make([]model.Key, n)
	for i := range p.Keys {
		p.Keys[i] = d.key()
	}
	w.Proof = p
	return w
}
func (d *wireDecoder) proof() engine.RangeProof {
	p := engine.RangeProof{Version: d.u8()}
	if p.Version != engine.RangeProofVersion && p.Version != engine.PointHitProofVersion {
		d.err = errWire
		return p
	}
	if d.flag() {
		f := &engine.FrozenRangeProof{First: d.u64(), End: d.u64(), Before: d.frozenBoundary(), After: d.frozenBoundary()}
		n := d.count(33)
		f.Parts = make([]engine.FrozenPart, n)
		for i := range f.Parts {
			part := &f.Parts[i]
			part.MainRoot = d.digest()
			if d.flag() {
				part.Partial = &engine.PartialFrozenPart{MinKey: d.key(), MaxKey: d.key(), Result: d.witness()}
			}
		}
		f.Index = index.Proof{Kind: string(d.blob()), Version: d.u8(), Data: d.blob()}
		p.Frozen = f
	}
	if d.flag() {
		w := d.witness()
		p.Active = &w
	}
	return p
}

func decodePoint(data []byte) (out pointResponse, err error) {
	d := wireDecoder{data: data}
	n := d.u32()
	if int(n) != len(data)-4 || string(d.take(4)) != "VLPQ" || d.u8() != 1 {
		return out, errWire
	}
	out.Found = d.flag()
	out.State = d.globalState()
	if out.Found {
		out.Row = model.Record{Key: d.key(), Value: d.blob()}
	}
	p := wireDecoder{data: d.blob()}
	out.Proof = p.proof()
	if d.err != nil || p.err != nil || len(d.data) != 0 || len(p.data) != 0 {
		return out, errWire
	}
	return out, nil
}
