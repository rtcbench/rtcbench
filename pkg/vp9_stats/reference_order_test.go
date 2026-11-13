package vp9_stats

import (
	"testing"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

func TestFlexibleLateReferencePictures(t *testing.T) {
	for _, mode := range []string{"older before dependent completes", "older after dependent completes", "markerless base prefix"} {
		for _, wrap := range []bool{false, true} {
			t.Run(mode+map[bool]string{true: " wrap", false: ""}[wrap], func(t *testing.T) {
				stats := NewFrameStatistics(32)
				keyPID, timestamp := uint16(0), uint32(1000)
				if wrap {
					keyPID, timestamp = 32766, ^uint32(0)-5000
				}
				send := func(picture, sid int, at int64) {
					pid := (keyPID + uint16(picture)) & 32767
					desc := vp9.PayloadDescriptor{I: 1, M: 1, F: 1, L: 1, B: 1, E: 1, PictureID: pid, SID: uint8(sid)}
					sequence := sid
					if sid > 0 {
						desc.DBit = 1
					}
					if picture != 0 {
						desc.P = 1
						desc.NumRefs = 1
						desc.PDiff[0] = 2
						desc.TID = 1
						sequence = 3 + sid
						if picture == 3 {
							desc.PDiff[0] = 1
							desc.TID = 2
							sequence = 6 + sid
						}
					}
					stats.AcceptPacket(at, uint16(sequence), timestamp+uint32(picture*3600), 100, &desc, sid == 2)
				}
				for sid := 0; sid < 3; sid++ {
					send(0, sid, 1000)
				}
				history, anchor := stats.flexHistory, stats.flexID
				switch mode {
				case "older before dependent completes":
					send(3, 0, 81000)
					for sid := 0; sid < 3; sid++ {
						send(2, sid, 82000+int64(sid))
					}
					for sid := 1; sid < 3; sid++ {
						send(3, sid, 83000+int64(sid))
					}
				case "older after dependent completes":
					for sid := 0; sid < 3; sid++ {
						send(3, sid, 81000+int64(sid))
					}
					if stats.flexHistory != history || stats.flexID != anchor {
						t.Fatal("held unit mutated reference history")
					}
					for sid := 0; sid < 3; sid++ {
						send(2, sid, 82000+int64(sid))
					}
				case "markerless base prefix":
					send(2, 0, 41000)
					for sid := 0; sid < 3; sid++ {
						send(3, sid, 81000+int64(sid))
					}
					if stats.flexHistory != history || stats.flexID != anchor {
						t.Fatal("lookahead mutated reference history")
					}
					for sid := 1; sid < 3; sid++ {
						send(2, sid, 82000+int64(sid))
					}
				}
				if stats.framesComplete != 3 || stats.framesLost != 0 || len(stats.pending) != 0 {
					t.Fatalf("complete=%d lost=%d pending=%d", stats.framesComplete, stats.framesLost, len(stats.pending))
				}
				history = stats.flexHistory
				send(2, 0, 100000)
				if stats.framesComplete != 3 || stats.flexHistory != history || len(stats.pending) != 0 {
					t.Fatal("already finalized picture readmitted")
				}
			})
		}
	}
}

func TestFlexiblePendingBoundsAndReadyEscape(t *testing.T) {
	for _, keyEscape := range []bool{false, true} {
		stats := NewFrameStatistics(128)
		var seq uint16
		flexibleFeed(stats, &seq, 0, 0, 15, 0, flexibleTestLayer{})
		flexibleFeed(stats, &seq, 1, 2, 15, 1, flexibleTestLayer{predicted: true, refs: []uint8{1}})
		flexibleFeed(stats, &seq, 2, 3, 15, 2, flexibleTestLayer{predicted: true, refs: []uint8{1}})
		ready := flexibleTestLayer{predicted: true, refs: []uint8{4}}
		if keyEscape {
			ready = flexibleTestLayer{}
		}
		flexibleFeed(stats, &seq, 3, 4, 15, 0, ready)
		if stats.framesComplete != 2 || stats.framesLost != 2 || len(stats.pending) != 0 {
			t.Fatalf("escape key=%v complete=%d lost=%d pending=%d", keyEscape, stats.framesComplete, stats.framesLost, len(stats.pending))
		}
	}
	for _, tuned := range []bool{false, true} {
		r := tuning.Default().Receiver
		if tuned {
			r.ReorderHold, r.MaxPendingPictures = 200*time.Millisecond, 32
		}
		stats := NewTunedFrameStatistics(128, r)
		var seq uint16
		flexibleFeed(stats, &seq, 0, 0, 15, 0, flexibleTestLayer{})
		for k := uint16(1); k <= 33; k++ {
			desc := vp9.PayloadDescriptor{I: 1, M: 1, F: 1, L: 1, P: 1, B: 1, E: 1, PictureID: 2 * k, NumRefs: 1, PDiff: [3]uint8{1}}
			stats.AcceptPacket(1000+int64(k), seq, 1000+uint32(k)*3600, 100, &desc, true)
			seq++
		}
		if !tuned {
			for now := int64(201002); now <= 10_001_002; now += 200_000 {
				stats.Tick(now)
			}
			if len(stats.pending) != 33 || stats.framesLost != 0 {
				t.Fatalf("default hold: pending=%d lost=%d", len(stats.pending), stats.framesLost)
			}
			continue
		}
		if len(stats.pending) != 32 || stats.framesLost != 1 {
			t.Fatalf("pending=%d lost=%d", len(stats.pending), stats.framesLost)
		}
		stats.Tick(201001)
		if stats.framesLost != 1 {
			t.Fatal("expired before 200ms")
		}
		stats.Tick(201002)
		if stats.framesLost != 2 {
			t.Fatal("did not expire at 200ms")
		}
	}
}
