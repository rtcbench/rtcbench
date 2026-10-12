package vp9_stats

import (
	"testing"

	"github.com/rtcbench/rtcbench/pkg/vp9"
)

func TestNonFlexibleWholePictureReordering(t *testing.T) {
	for _, first := range []uint16{10, 65535} {
		stats := NewFrameStatistics(32)
		send := func(picture int, at int64) {
			desc := vp9.PayloadDescriptor{L: 1, B: 1, E: 1, TL0PicIdx: uint8(254 + picture)}
			if picture > 0 {
				desc.P = 1
			}
			stats.AcceptPacket(at, first+uint16(picture), uint32(1000+picture*3600), 100, &desc, true)
		}
		send(0, 1000)
		send(2, 81000)
		if stats.framesComplete != 1 || stats.framesLost != 0 || stats.lastTL0 != 254 {
			t.Fatal("a sequence gap advanced reference state before repair")
		}
		send(1, 101000)
		if stats.framesComplete != 3 || stats.framesLost != 0 || len(stats.pending) != 0 {
			t.Fatalf("first=%d complete=%d lost=%d pending=%d", first, stats.framesComplete, stats.framesLost, len(stats.pending))
		}
	}
}

func TestTickExpiresTrailingPictures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		desc     vp9.PayloadDescriptor
		complete int64
	}{
		{"markerless", vp9.PayloadDescriptor{B: 1, E: 1}, 1},
		{"incomplete", vp9.PayloadDescriptor{B: 1}, 0},
		{"flexible missing reference", vp9.PayloadDescriptor{I: 1, F: 1, B: 1, E: 1, P: 1, PictureID: 2, NumRefs: 1, PDiff: [3]uint8{1}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats := NewFrameStatistics(32)
			stats.AcceptPacket(1000, 10, 3600, 100, &tc.desc, false)
			stats.Tick(200999)
			if len(stats.pending) != 1 {
				t.Fatal("picture expired early")
			}
			stats.Tick(201000)
			if len(stats.pending) != 0 || stats.framesComplete != tc.complete || stats.framesLost != 1-tc.complete {
				t.Fatalf("complete=%d lost=%d pending=%d", stats.framesComplete, stats.framesLost, len(stats.pending))
			}
			stats.Tick(1001000)
			if stats.lastIntervalFPS != float32(tc.complete) {
				t.Fatalf("interval FPS=%v", stats.lastIntervalFPS)
			}
		})
	}
}

func TestPendingPictureKeepsItsResolution(t *testing.T) {
	stats := NewFrameStatistics(32)
	key := vp9.PayloadDescriptor{B: 1, E: 1, SSResolutionPresent: 1, SSNumLayers: 1}
	key.SSWidths[0], key.SSHeights[0] = 640, 360
	stats.AcceptPacket(1000, 10, 3600, 100, &key, true)
	predicted := vp9.PayloadDescriptor{B: 1, E: 1, P: 1}
	stats.AcceptPacket(41000, 11, 7200, 100, &predicted, false)
	key.E = 0
	key.SSWidths[0], key.SSHeights[0] = 1280, 720
	stats.AcceptPacket(81000, 12, 10800, 100, &key, false)
	if stats.framesComplete != 2 || stats.frameWidth != 640 || stats.frameHeight != 360 {
		t.Fatalf("complete=%d resolution=%dx%d", stats.framesComplete, stats.frameWidth, stats.frameHeight)
	}
}
