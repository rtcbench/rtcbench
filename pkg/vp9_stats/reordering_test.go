package vp9_stats

import (
	"strings"
	"testing"

	"github.com/rtcbench/rtcbench/pkg/vp9"
)

func TestFrameCompletenessAfterReordering(t *testing.T) {
	for _, tc := range []struct {
		name string
		seq  []uint16
		lost int64
	}{
		{"in order", []uint16{10, 11, 12, 13}, 0},
		{"gap recovered", []uint16{10, 11, 13, 12}, 0},
		{"first packet late", []uint16{11, 12, 10, 13}, 0},
		{"duplicates", []uint16{10, 11, 11, 12, 13}, 0},
		{"duplicate does not fill gap", []uint16{10, 11, 13, 13}, 1},
		{"gap remains", []uint16{10, 13, 12}, 1},
		{"start missing", []uint16{11, 12, 13}, 1},
		{"end missing", []uint16{10, 11, 12}, 1},
		{"wrapped gap recovered", []uint16{65534, 0, 65535, 1}, 0},
		{"wrapped first late", []uint16{0, 65535, 1, 65534}, 0},
		{"wrapped gap remains", []uint16{65534, 0, 1}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats := NewFrameStatistics(64)
			first := uint16(10)
			if strings.HasPrefix(tc.name, "wrapped") {
				first = 65534
			}
			for i, seq := range tc.seq {
				stats.AcceptPacket(int64(100000+i), seq, 9000, 1000, framePacket(int(uint16(seq-first)), 4), seq == first+3)
			}
			stats.AcceptPacket(400000, 100, 12000, 1000, framePacket(0, 2), false)
			if stats.framesLost != tc.lost || stats.framesComplete != 1-tc.lost {
				t.Fatalf("complete=%d lost=%d; want lost=%d", stats.framesComplete, stats.framesLost, tc.lost)
			}
		})
	}
}

func TestLateFrameDoesNotCountTwice(t *testing.T) {
	stats := NewFrameStatistics(64)
	for i := 0; i < 3; i++ {
		stats.AcceptPacket(int64(i), uint16(i), uint32(i*3600), 100, framePacket(0, 1), true)
	}
	stats.AcceptPacket(4, 0, 0, 100, framePacket(0, 1), true)
	stats.AcceptPacket(5, 3, 10800, 100, framePacket(0, 1), true)
	if stats.framesComplete != 4 || stats.framesLost != 0 {
		t.Fatalf("complete=%d lost=%d", stats.framesComplete, stats.framesLost)
	}
}

func framePacket(index, count int) *vp9.PayloadDescriptor {
	d := &vp9.PayloadDescriptor{}
	if index == 0 {
		d.B = 1
	}
	if index == count-1 {
		d.E = 1
	}
	return d
}
