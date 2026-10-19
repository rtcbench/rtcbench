package vp9_stats

import (
	"math/rand"
	"testing"
)

func TestSequenceSet(t *testing.T) {
	tests := []struct {
		name    string
		packets []uint16
	}{
		{"ordered", []uint16{10, 11, 12, 13, 14}},
		{"reverse", []uint16{14, 13, 12, 11, 10}},
		{"duplicates", []uint16{10, 11, 10, 12, 11, 12}},
		{"gap", []uint16{10, 12, 11, 12, 14, 13}},
		{"wrap", []uint16{65534, 65535, 0, 1, 65535, 0}},
		{"reverse wrap", []uint16{1, 0, 65535, 65534, 1}},
		{"gap across wrap", []uint16{65534, 0, 65535, 2, 1, 0}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assertSequenceSet(t, test.packets)
		})
	}
}

func TestSequenceSetFullSequenceSpace(t *testing.T) {
	packets := make([]uint16, 2*65536)
	for i := range packets {
		packets[i] = uint16(65000 + i)
	}
	assertSequenceSet(t, packets)
}

func TestSequenceSetRandomized(t *testing.T) {
	for seed := int64(0); seed < 32; seed++ {
		rng := rand.New(rand.NewSource(seed))
		packets := make([]uint16, 3000)
		for i := range packets {
			packets[i] = uint16(rng.Intn(512) + 65000)
		}
		assertSequenceSet(t, packets)
	}
}

func TestSequenceSetContiguousPacketsDoNotAllocate(t *testing.T) {
	allocs := testing.AllocsPerRun(100, func() {
		var set sequenceSet
		for i := 0; i < 1500; i++ {
			set.add(uint16(65000 + i))
		}
	})
	if allocs != 0 {
		t.Fatalf("contiguous packets allocated %v times", allocs)
	}
}

func assertSequenceSet(t *testing.T, packets []uint16) {
	t.Helper()
	var set sequenceSet
	reference := make(map[uint16]struct{})
	for _, sequence := range packets {
		_, duplicate := reference[sequence]
		added := set.add(sequence)
		reference[sequence] = struct{}{}
		if added == duplicate || set.len() != len(reference) {
			t.Fatalf("sequence %d: added=%t, count=%d; duplicate=%t, want count=%d", sequence, added, set.len(), duplicate, len(reference))
		}
	}
}
