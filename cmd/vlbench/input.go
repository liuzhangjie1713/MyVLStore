package main

import (
	"encoding/binary"
	"errors"
	"time"

	"VLStore/model"
)

const inputVersion = "even-key/splitmix64-counter-v1"

func (o options) validate() error {
	if o.Records == 0 || o.Records > (^uint64(0))/2 || o.Batch < 1 || o.ValueSize < 0 || uint64(o.ValueSize) > uint64(^uint32(0)) {
		return errors.New("invalid record count, batch, or value size")
	}
	if uint64(o.Batch) > (64<<20)/uint64(max(1, o.ValueSize)) || o.Records > (^uint64(0))/uint64(20+o.ValueSize) {
		return errors.New("input batch exceeds 64MiB or logical length overflows")
	}
	return nil
}

func key(i uint64) model.Key { return model.KeyFromUint64(2 * (i + 1)) }

// Each value depends only on its index and seed, never on batch boundaries.
func fillValue(dst []byte, index, seed uint64) {
	state := seed + index*0x9e3779b97f4a7c15
	for off := 0; off < len(dst); off += 8 {
		state += 0x9e3779b97f4a7c15
		z := state
		z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		z ^= z >> 31
		if len(dst)-off >= 8 {
			binary.LittleEndian.PutUint64(dst[off:off+8], z)
		} else {
			for i := off; i < len(dst); i++ {
				dst[i] = byte(z)
				z >>= 8
			}
		}
	}
}

func inputBuffer(o options) []model.Record {
	n := min(uint64(o.Batch), o.Records)
	rows := make([]model.Record, int(n))
	data := make([]byte, int(n)*o.ValueSize)
	for i := range rows {
		a, b := i*o.ValueSize, (i+1)*o.ValueSize
		rows[i].Value = data[a:b:b]
	}
	return rows
}

func fillBatch(rows []model.Record, first, seed uint64) {
	for i := range rows {
		index := first + uint64(i)
		rows[i].Key = key(index)
		fillValue(rows[i].Value, index, seed)
	}
}

func generate(o options) (any, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	rows := inputBuffer(o)
	var checksum uint64
	started := time.Now()
	for first := uint64(0); first < o.Records; {
		n := min(uint64(len(rows)), o.Records-first)
		batch := rows[:int(n)]
		fillBatch(batch, first, o.Seed)
		for _, row := range batch {
			checksum += uint64(row.Key[15])
			if len(row.Value) > 0 {
				checksum += uint64(row.Value[len(row.Value)-1])
			}
		}
		first += n
	}
	elapsed := time.Since(started)
	return map[string]any{
		"status": "success", "input_version": inputVersion, "options": o,
		"elapsed_ns": elapsed.Nanoseconds(), "records_per_second": float64(o.Records) / elapsed.Seconds(),
		"logical_mib_per_second": float64(o.Records) * float64(16+o.ValueSize) / (1 << 20) / elapsed.Seconds(),
		"checksum":               checksum,
	}, nil
}
