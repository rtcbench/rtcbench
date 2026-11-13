package vp9_stats

import (
	"testing"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

func lateRepairRun(r tuning.Receiver, repairDelay int64) (complete, lost int64, requests int) {
	stats := NewTunedFrameStatistics(64, r)
	stats.SetOnFrameLost(func(int64) { requests++ })
	type held struct {
		at  int64
		seq uint16
		ts  uint32
		d   vp9.PayloadDescriptor
	}
	var repair *held
	var seq uint16
	for pic := 0; pic < 60; pic++ {
		now := int64(1000 + pic*33_333)
		ts := uint32(pic * 3000)
		for k := 0; k < 2; k++ {
			d := vp9.PayloadDescriptor{F: 1, I: 1, M: 1, PictureID: uint16(pic), B: uint8(1 - k), E: uint8(k)}
			if pic > 0 {
				d.P, d.NumRefs, d.PDiff[0] = 1, 1, 1
			}
			if pic == 5 && k == 1 {
				repair = &held{now + repairDelay, seq, ts, d}
			} else {
				stats.AcceptPacket(now+int64(k)*100, seq, ts, 100, &d, k == 1)
			}
			seq++
		}
		if repair != nil && repair.at > now && repair.at <= now+33_333 {
			stats.AcceptRecoveredPacket(repair.at, repair.seq, repair.ts, 102, &repair.d, true)
			repair = nil
		}
		stats.Tick(now + 20_000)
	}
	return stats.framesComplete, stats.framesLost, requests
}

func TestLateRepairDecodesTheWaitingChain(t *testing.T) {
	for _, delay := range []int64{150_000, 250_000, 400_000, 1_500_000} {
		complete, lost, requests := lateRepairRun(tuning.Default().Receiver, delay)
		if complete != 60 || lost != 0 || requests != 0 {
			t.Fatalf("repair after %d ms: complete=%d lost=%d requests=%d", delay/1000, complete, lost, requests)
		}
	}
	r := tuning.Default().Receiver
	r.ReorderHold = 200 * time.Millisecond
	if complete, lost, _ := lateRepairRun(r, 400_000); complete != 5 || lost == 0 {
		t.Fatalf("tuned hold did not bound the wait: complete=%d lost=%d", complete, lost)
	}
}

func TestNonFlexibleMissingPictureDoesNotHoldLaterPictures(t *testing.T) {
	stats := NewFrameStatistics(64)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now/1000) })
	var seq uint16
	var tl0 uint8
	pattern := []uint8{0, 2, 1, 2}
	var decodedAfterGap int64
	for pic := 0; pic < 150; pic++ {
		now := int64(1000 + pic*33_333)
		tid := pattern[pic%4]
		if tid == 0 && pic > 0 {
			tl0++
		}
		d := vp9.PayloadDescriptor{I: 1, M: 1, PictureID: uint16(pic), L: 1, TID: tid, TL0PicIdx: tl0, B: 1, E: 1}
		if pic > 0 {
			d.P = 1
		}
		if pic != 6 {
			stats.AcceptPacket(now, seq, uint32(pic*3000), 100, &d, true)
		}
		if pic == 8 {
			decodedAfterGap = stats.framesComplete
		}
		seq++
		stats.Tick(now + 20_000)
	}
	if decodedAfterGap != 7 || stats.framesComplete != 148 || stats.framesLost != 1 || len(requests) != 0 {
		t.Fatalf("decoded by picture 8=%d complete=%d lost=%d requests=%v", decodedAfterGap, stats.framesComplete, stats.framesLost, requests)
	}
}

func TestNonFlexibleTemporalLayerReferences(t *testing.T) {
	for _, tc := range []struct {
		name       string
		incomplete int
		wantLost   int64
	}{
		{"lost T2 is not a reference", 1, 1},
		{"lost T1 breaks the next T2", 2, 2},
		{"lost T0 breaks the group and the chain", 4, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats := NewFrameStatistics(64)
			var seq uint16
			pattern := []uint8{0, 2, 1, 2}
			for pic := 0; pic < 8; pic++ {
				now := int64(1000 + pic*33_333)
				d := vp9.PayloadDescriptor{I: 1, M: 1, PictureID: uint16(pic), L: 1, TID: pattern[pic%4], TL0PicIdx: uint8(pic / 4), B: 1, E: 1}
				if pic > 0 {
					d.P = 1
				}
				if pic == tc.incomplete {
					d.E = 0
					seq++
				}
				stats.AcceptPacket(now, seq, uint32(pic*3000), 100, &d, d.E != 0)
				seq++
			}
			if stats.framesLost+int64(len(stats.pending)) != tc.wantLost || stats.framesComplete != 8-tc.wantLost {
				t.Fatalf("complete=%d lost=%d pending=%d", stats.framesComplete, stats.framesLost, len(stats.pending))
			}
		})
	}
}
