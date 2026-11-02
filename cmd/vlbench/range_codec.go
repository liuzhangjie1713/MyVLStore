package main

import (
	"encoding/binary"

	"VLStore/engine"
	"VLStore/model"
)

// VLRQ v1 shares State/proof encodings with VLPQ, and carries a u64 row
// count followed by complete records. Result bytes include the 8-byte count.
func encodeRange(state engine.State, rows []model.Record, proof engine.RangeProof) ([]byte, int, int, error) {
	recordBytes := 8
	for _, row := range rows {
		if uint64(len(row.Value)) > uint64(^uint32(0)) {
			return nil, 0, 0, errWire
		}
		recordBytes += 20 + len(row.Value)
	}
	capacity := 321 + recordBytes + proof.PayloadBytes() + 64
	if capacity < 0 || uint64(capacity) > uint64(^uint32(0)) {
		return nil, 0, 0, errWire
	}
	e := wireEncoder{data: make([]byte, 0, capacity)}
	e.u32(0)
	e.raw([]byte("VLRQ"))
	e.u8(1)
	e.u8(0)
	e.globalState(state)
	e.u64(uint64(len(rows)))
	for _, row := range rows {
		e.raw(row.Key[:])
		e.blob(row.Value)
	}
	offset := len(e.data)
	e.u32(0)
	start := len(e.data)
	e.proof(proof)
	proofBytes := len(e.data) - start
	binary.BigEndian.PutUint32(e.data[offset:], uint32(proofBytes))
	binary.BigEndian.PutUint32(e.data, uint32(len(e.data)-4))
	return e.data, proofBytes, recordBytes, nil
}

type rangeResponse struct {
	State engine.State
	Rows  []model.Record
	Proof engine.RangeProof
}

func decodeRange(data []byte) (out rangeResponse, err error) {
	d := wireDecoder{data: data}
	n := d.u32()
	if int(n) != len(data)-4 || string(d.take(4)) != "VLRQ" || d.u8() != 1 || d.u8() != 0 {
		return out, errWire
	}
	out.State = d.globalState()
	count := d.u64()
	if count > uint64(len(d.data)/20) {
		return out, errWire
	}
	out.Rows = make([]model.Record, int(count))
	for i := range out.Rows {
		out.Rows[i] = model.Record{Key: d.key(), Value: d.blob()}
	}
	p := wireDecoder{data: d.blob()}
	out.Proof = p.proof()
	if d.err != nil || p.err != nil || len(d.data) != 0 || len(p.data) != 0 {
		return out, errWire
	}
	return out, nil
}
