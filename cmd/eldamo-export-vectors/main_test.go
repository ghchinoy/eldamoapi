package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

func TestReadRawFloat32Stream_FiltersToValidIDs(t *testing.T) {
	var raw bytes.Buffer
	_ = binary.Write(&raw, binary.LittleEndian, uint32(3))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(4))

	rows := []struct {
		id  uint64
		vec [4]float32
	}{
		{101, [4]float32{1, 0, 0, 0}},
		{999, [4]float32{0, 1, 0, 0}}, // filtered out (nested precursor)
		{202, [4]float32{0, 0, 1, 0}},
	}
	for _, r := range rows {
		_ = binary.Write(&raw, binary.LittleEndian, r.id)
		for _, v := range r.vec {
			_ = binary.Write(&raw, binary.LittleEndian, math.Float32bits(v))
		}
	}

	valid := map[uint64]bool{101: true, 202: true}
	ids, vecs, dims, err := readRawFloat32Stream(&raw, valid)
	if err != nil {
		t.Fatalf("readRawFloat32Stream error: %v", err)
	}
	if dims != 4 || len(ids) != 2 || ids[0] != 101 || ids[1] != 202 || len(vecs) != 8 {
		t.Fatalf("got ids=%v dims=%d len(vecs)=%d, want [101 202], 4, 8", ids, dims, len(vecs))
	}
}
