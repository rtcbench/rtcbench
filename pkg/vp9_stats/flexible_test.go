package vp9_stats

import (
	"testing"

	"github.com/rtcbench/rtcbench/pkg/vp9"
)

type flexibleTestLayer struct {
	predicted, interLayer bool
	refs                  []uint8
}

func flexibleFeed(stats *FrameStatistics, sequence *uint16, picture int, pid uint16, bits, tid uint8, layers ...flexibleTestLayer) {
	for sid, layer := range layers {
		desc := vp9.PayloadDescriptor{I: 1, F: 1, L: 1, B: 1, E: 1, PictureID: pid, TID: tid, SID: uint8(sid)}
		if bits == 15 {
			desc.M = 1
		}
		if layer.predicted {
			desc.P = 1
		}
		if layer.interLayer {
			desc.DBit = 1
		}
		desc.NumRefs = uint8(len(layer.refs))
		copy(desc.PDiff[:], layer.refs)
		stats.AcceptPacket(int64(1000+picture*40000), *sequence, uint32(1000+picture*3600), 100, &desc, sid == len(layers)-1)
		(*sequence)++
	}
}

func TestFlexibleTemporalReferences(t *testing.T) {
	for _, tc := range []struct {
		name string
		pids []uint16
		refs [][]uint8
		want []bool
	}{
		{"lost base", []uint16{0, 4, 12, 16, 20}, [][]uint8{nil, {4}, {4}, {4}, {16}}, []bool{true, true, false, false, true}},
		{"lost middle", []uint16{0, 1, 3, 4, 5}, [][]uint8{nil, {1}, {1}, {4}, {1}}, []bool{true, true, false, true, true}},
		{"multiple references", []uint16{0, 1, 2, 3, 5, 6}, [][]uint8{nil, {1}, {1, 2}, {1, 2, 3}, {1, 5}, {3}}, []bool{true, true, true, true, false, true}},
		{"duplicate reference", []uint16{0, 1}, [][]uint8{nil, {1, 1}}, []bool{true, false}},
		{"history tags", []uint16{0, 127, 128, 257}, [][]uint8{nil, {127}, {1}, {1}}, []bool{true, true, true, false}},
		{"repeated id", []uint16{0, 1, 1, 2}, [][]uint8{nil, {1}, {1}, nil}, []bool{true, true, false, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats := NewFrameStatistics(768)
			var sequence uint16
			for i, pid := range tc.pids {
				before := stats.framesComplete
				tid := uint8(0)
				if len(tc.refs[i]) > 0 {
					tid = [4]uint8{0, 2, 1, 2}[pid%4]
				}
				flexibleFeed(stats, &sequence, i, pid, 15, tid, flexibleTestLayer{predicted: len(tc.refs[i]) > 0, refs: tc.refs[i]})
				if (stats.framesComplete == before+1) != tc.want[i] {
					t.Fatalf("PID %d references %v: complete=%d lost=%d, wanted readiness %v", pid, tc.refs[i], stats.framesComplete, stats.framesLost, tc.want[i])
				}
			}
		})
	}
}

func TestFlexibleSpatialReferences(t *testing.T) {
	stats := NewFrameStatistics(768)
	var sequence uint16
	key := flexibleTestLayer{}
	upperKey := flexibleTestLayer{interLayer: true}
	base := flexibleTestLayer{predicted: true, refs: []uint8{1}}
	upper := flexibleTestLayer{predicted: true, interLayer: true, refs: []uint8{1}}
	flexibleFeed(stats, &sequence, 0, 0, 15, 0, key, upperKey, upperKey)
	flexibleFeed(stats, &sequence, 1, 1, 15, 0, base)
	flexibleFeed(stats, &sequence, 2, 2, 15, 0, base, upper, upper)
	if stats.framesComplete != 2 || stats.flexHistory[2].ready != 0 {
		t.Fatalf("failed upper references allowed a partial temporal unit: complete=%d mask=%b", stats.framesComplete, stats.flexHistory[2].ready)
	}
	olderBase := flexibleTestLayer{predicted: true, refs: []uint8{2}}
	flexibleFeed(stats, &sequence, 3, 3, 15, 0, olderBase, upperKey, key)
	if stats.lastFrameSID != 2 || stats.flexHistory[3].ready != 7 {
		t.Fatalf("upper refresh failed: SID=%d mask=%b", stats.lastFrameSID, stats.flexHistory[3].ready)
	}
	flexibleFeed(stats, &sequence, 4, 4, 15, 0, base, upper, upper)
	if stats.framesComplete != 4 || stats.flexHistory[4].ready != 7 {
		t.Fatalf("current-picture D references failed: complete=%d mask=%b", stats.framesComplete, stats.flexHistory[4].ready)
	}
	flexibleFeed(stats, &sequence, 5, 5, 15, 0, key)
	flexibleFeed(stats, &sequence, 6, 6, 15, 0, base, upper, upper)
	if stats.framesComplete != 5 || stats.flexHistory[6].ready != 0 {
		t.Fatalf("base key reused upper history: complete=%d mask=%b", stats.framesComplete, stats.flexHistory[6].ready)
	}
}

func TestFlexibleMissingMarkerDoesNotSeedReferences(t *testing.T) {
	stats := NewFrameStatistics(32)
	key := vp9.PayloadDescriptor{I: 1, M: 1, F: 1, L: 1, B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &key, false)
	inter := vp9.PayloadDescriptor{I: 1, M: 1, F: 1, L: 1, P: 1, B: 1, E: 1, PictureID: 1, NumRefs: 1, PDiff: [3]uint8{1}}
	stats.AcceptPacket(41000, 1, 4600, 100, &inter, true)
	if stats.framesComplete != 0 || stats.framesLost != 0 || len(stats.pending) != 2 || stats.flexHistory[0].ready != 0 {
		t.Fatalf("unmarked prefix seeded references: complete=%d lost=%d", stats.framesComplete, stats.framesLost)
	}
	key.PictureID = 2
	stats.AcceptPacket(81000, 2, 8200, 100, &key, true)
	if stats.framesComplete != 1 || stats.framesLost != 2 {
		t.Fatal("marked base-only key failed to recover")
	}
}
func TestFlexiblePictureIDWrap(t *testing.T) {
	for _, tc := range []struct {
		name string
		pids []uint16
		bits []uint8
	}{
		{"seven", []uint16{126, 127, 0, 1}, []uint8{7, 7, 7, 7}},
		{"fifteen", []uint16{32766, 32767, 0, 1}, []uint8{15, 15, 15, 15}},
		{"width changes", []uint16{110, 111, 112, 113}, []uint8{7, 15, 7, 15}},
		{"width truncation", []uint16{447, 64, 65}, []uint8{15, 7, 15}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats := NewFrameStatistics(768)
			var sequence uint16
			for i, pid := range tc.pids {
				layer := flexibleTestLayer{}
				if i != 0 {
					layer.predicted, layer.refs = true, []uint8{1}
				}
				flexibleFeed(stats, &sequence, i, pid, tc.bits[i], 0, layer)
			}
			if stats.framesComplete != int64(len(tc.pids)) || stats.framesLost != 0 {
				t.Fatalf("wrap lost references: complete=%d lost=%d", stats.framesComplete, stats.framesLost)
			}
		})
	}
}

func TestFlexibleModeDiscontinuity(t *testing.T) {
	stats := NewFrameStatistics(768)
	var sequence uint16
	flexibleFeed(stats, &sequence, 0, 0, 15, 0, flexibleTestLayer{})
	ordinary := vp9.PayloadDescriptor{B: 1, E: 1}
	stats.AcceptPacket(41000, sequence, 4600, 100, &ordinary, true)
	sequence++
	flexibleFeed(stats, &sequence, 2, 1, 15, 2, flexibleTestLayer{predicted: true, refs: []uint8{1}})
	if stats.framesComplete != 2 || stats.framesLost != 1 || len(stats.pending) != 0 {
		t.Fatalf("mode change reused old flexible references: complete=%d lost=%d", stats.framesComplete, stats.framesLost)
	}
}
