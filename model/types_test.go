package model_test

import (
	"encoding/binary"
	"testing"

	"VLStore/model"
)

func TestCompositeKeyOrderAndEncoding(t *testing.T) {
	keys := []model.Key{{}, model.NewKey(0, ^uint64(0)), model.NewKey(1, 0), model.NewKey(^uint64(0), ^uint64(0))}
	for i, key := range keys {
		if i > 0 && keys[i-1].Compare(key) >= 0 {
			t.Fatal("composite key order")
		}
	}
	k := model.NewKey(11, 29)
	if binary.BigEndian.Uint64(k[:8]) != 11 || binary.BigEndian.Uint64(k[8:]) != 29 {
		t.Fatal("key encoding")
	}
	if model.KeyFromUint64(29) != model.NewKey(0, 29) {
		t.Fatal("integer key conversion")
	}
}
