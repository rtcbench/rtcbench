package ivf

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

func TestSendLoopStartsWithTheLayersOfTheStartRate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		delta := BuildSuperframe([][]byte{{0x86, 0, 0, 0, 0}, {0x86, 0, 0, 0, 0}, {0x86, 0, 0, 0, 0}})
		frames := []Frame{{threeLayerKey, 40 * time.Millisecond}}
		for range 7 {
			frames = append(frames, Frame{delta, 40 * time.Millisecond})
		}
		source := NewMemSource(&PreloadedCameras{Files: [][]Frame{frames}})
		track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP9, ClockRate: 90000}, "video", "start")
		if err != nil {
			t.Fatal(err)
		}
		binding := &probeTrackContext{packets: make(chan probeWirePacket, 100000)}
		if _, err := track.Bind(binding); err != nil {
			t.Fatal(err)
		}
		var target atomic.Int64
		target.Store(int64(tuning.Default().BandwidthEstimation.StartBitrateKbps * 1000))
		var allocated atomic.Int64
		cfg := SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 1, TargetBitrateBps: 3_500_000, LayerBitratesBps: []int{200_000, 800_000, 2_500_000},
			Widths: []uint16{480, 960, 1920}, Heights: []uint16{270, 540, 1080}, MaxAllocatedBitrate: func(bps int) { allocated.Store(int64(bps)) }}
		go SVCLoopIntoTrackUntil(ctx, log.NewRegistry(nil, nil).NewLogger("ivf", ""), track, source, cfg, func() int { return int(target.Load()) })
		time.Sleep(100 * time.Millisecond)
		if got := allocated.Load(); got != 4_503_000 {
			t.Fatalf("max allocated bitrate %d, want 257+879+3367 kbps", got)
		}
		target.Store(5_000_000)
		time.Sleep(500 * time.Millisecond)
		cancel()
		synctest.Wait()
		var pictures []int
		var last uint32
		for len(binding.packets) > 0 {
			p := <-binding.packets
			var desc vp9.PayloadDescriptor
			if err := vp9.ParseVP9PayloadDescriptor(p.payload, &desc); err != nil {
				t.Fatal(err)
			}
			if len(pictures) == 0 || p.header.Timestamp != last {
				pictures, last = append(pictures, 0), p.header.Timestamp
			}
			pictures[len(pictures)-1] = max(pictures[len(pictures)-1], int(desc.SID))
		}
		if len(pictures) < 10 {
			t.Fatalf("%d pictures", len(pictures))
		}
		for i, top := range pictures[:10] {
			if want := map[bool]int{true: 0, false: 2}[i < 8]; top != want {
				t.Fatalf("top spatial layers by picture %v, want only the base layer until the key picture at 8", pictures)
			}
		}
	})
}

func TestLadderFamilySizesDoubleToTheConfiguredLayers(t *testing.T) {
	l := &Ladder{encodings: []ladderEncoding{
		{base: 180, widths: []uint16{320, 640}, heights: []uint16{180, 360}},
		{base: 270, widths: []uint16{480, 960, 1920}, heights: []uint16{270, 540, 1080}},
	}}
	widths, heights := l.familySizes(180, 3)
	if got := svcMaxBitrate(widths, heights); got != 2_084_000 {
		t.Fatalf("180p family %v x %v: %d bps, want 142+418+1524 kbps", widths, heights, got)
	}
	if got := svcMaxBitrate(l.familySizes(270, 3)); got != 4_503_000 {
		t.Fatalf("270p family: %d bps", got)
	}
}
