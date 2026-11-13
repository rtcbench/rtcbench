package ivf

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/vp9"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

type padCall struct {
	at      time.Time
	bytes   int
	written int
}

func runPadded(t *testing.T, frame []byte, target int64, duration time.Duration, layerRates ...int) (time.Time, []probeWirePacket, []padCall) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	key := BuildSuperframe([][]byte{frame, {0x87, 0, 0, 0, 0}})
	source := NewMemSource(&PreloadedCameras{Files: [][]Frame{{{key, 40 * time.Millisecond}}}})
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP9, ClockRate: 90000}, "video", "padding")
	if err != nil {
		t.Fatal(err)
	}
	binding := &probeTrackContext{packets: make(chan probeWirePacket, 100000)}
	if _, err := track.Bind(binding); err != nil {
		t.Fatal(err)
	}
	var calls []padCall
	var rate atomic.Int64
	rate.Store(target)
	if layerRates == nil {
		layerRates = []int{100_000, 5_000_000}
	}
	cfg := SVCConfig{NumSpatialLayers: 2, NumTemporalLayers: 1, TargetBitrateBps: 1_000_000, LayerBitratesBps: layerRates, PaddingBitrateBps: 600_000, Tuning: tuned(func(t *tuning.WebRTC) { t.Pacing.BurstInterval = 0 })}
	cfg.Pad = func(bytes int) int {
		calls = append(calls, padCall{time.Now(), bytes, len(binding.packets)})
		return bytes
	}
	start := time.Now()
	go SVCLoopIntoTrackUntil(ctx, log.NewRegistry(nil, nil).NewLogger("ivf", ""), track, source, cfg, func() int { return int(rate.Load()) })
	time.Sleep(duration)
	cancel()
	synctest.Wait()
	var packets []probeWirePacket
	for len(binding.packets) > 0 {
		packets = append(packets, <-binding.packets)
	}
	return start, packets, calls
}

func egress(start time.Time, packets []probeWirePacket, calls []padCall) int {
	total := 0
	for _, p := range packets {
		if at := p.at.Sub(start); at >= 100*time.Millisecond && at < 1100*time.Millisecond {
			total += tuning.Default().Encoder.PacketOverheadBytes + len(p.payload)
		}
	}
	for _, c := range calls {
		if at := c.at.Sub(start); at >= 100*time.Millisecond && at < 1100*time.Millisecond {
			total += c.bytes
		}
	}
	return total * 8
}

func padRequests(calls []padCall) []padCall {
	var out []padCall
	for _, c := range calls {
		if c.bytes > 0 {
			out = append(out, c)
		}
	}
	return out
}

func TestPaddingFollowsChromiumsCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		frame := []byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0}
		start, packets, calls := runPadded(t, frame, 2_000_000, 1100*time.Millisecond)
		requests := padRequests(calls)
		if len(requests) < 150 {
			t.Fatalf("padding requests=%d", len(requests))
		}
		for i, c := range requests {
			if c.bytes != 600_000*5/1000/8 {
				t.Fatalf("request of %d bytes, want 5 ms of 600 kbps", c.bytes)
			}
			if c.written == 0 || !packets[c.written-1].header.Marker || (c.written < len(packets) && packets[c.written].at.Before(c.at)) {
				t.Fatal("padding requested while a picture was queued")
			}
			if i > 0 && c.at.Sub(requests[i-1].at) < 5*time.Millisecond {
				t.Fatalf("requests %v apart", c.at.Sub(requests[i-1].at))
			}
		}
		// Egress fills to min(pad-up-to, target) = 600 kbps.
		if got := egress(start, packets, calls); got < 590_000 || got > 610_000 {
			t.Fatalf("egress=%d bps", got)
		}
	})
}

func TestPaddingFollowsTargetBelowPadUpTo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		frame := []byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0}
		start, packets, calls := runPadded(t, frame, 300_000, 1100*time.Millisecond)
		if got := egress(start, packets, calls); got < 290_000 || got > 310_000 {
			t.Fatalf("egress=%d bps, want the 300 kbps target", got)
		}
	})
}

func TestMediaAbovePaddingRateSendsNoPadding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		frame := make([]byte, 4000) // 800 kbps of media at 25 fps exceeds min(600 kbps, target)
		copy(frame, []byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0})
		_, _, calls := runPadded(t, frame, 2_000_000, time.Second)
		for _, c := range calls {
			if c.bytes > 0 {
				t.Fatalf("padded while media exceeded the padding rate: %+v", c)
			}
		}
	})
}

func TestPaddingWithEveryLayerOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		frame := []byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0}
		// 2 Mbps enables both layers (start rates 100k, 1M); padding still fills to min(pad-up-to, target).
		start, packets, calls := runPadded(t, frame, 2_000_000, 1100*time.Millisecond, 100_000, 900_000)
		top := false
		for _, p := range packets {
			var desc vp9.PayloadDescriptor
			if err := vp9.ParseVP9PayloadDescriptor(p.payload, &desc); err == nil && desc.SID == 1 {
				top = true
			}
		}
		if !top {
			t.Fatal("the top layer is off")
		}
		if got := egress(start, packets, calls); got < 590_000 || got > 610_000 {
			t.Fatalf("egress=%d bps with every layer on", got)
		}
	})
}

func TestPaddingDisabled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		key := BuildSuperframe([][]byte{{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0}, {0x87, 0, 0, 0, 0}})
		source := NewMemSource(&PreloadedCameras{Files: [][]Frame{{{key, 40 * time.Millisecond}}}})
		track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP9, ClockRate: 90000}, "video", "padding")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := track.Bind(&probeTrackContext{packets: make(chan probeWirePacket, 100000)}); err != nil {
			t.Fatal(err)
		}
		requested := 0
		cfg := SVCConfig{NumSpatialLayers: 2, NumTemporalLayers: 1, TargetBitrateBps: 1_000_000, LayerBitratesBps: []int{100_000, 5_000_000}, PaddingBitrateBps: 600_000,
			Tuning: tuned(func(t *tuning.WebRTC) { t.Padding.Enabled = false })}
		cfg.Pad = func(bytes int) int {
			requested += bytes
			return bytes
		}
		go SVCLoopIntoTrackUntil(ctx, log.NewRegistry(nil, nil).NewLogger("ivf", ""), track, source, cfg, func() int { return 2_000_000 })
		time.Sleep(time.Second)
		cancel()
		synctest.Wait()
		if requested != 0 {
			t.Fatalf("requested %d bytes of padding with padding disabled", requested)
		}
	})
}

// Pad also reports the retransmissions sent since its previous call. Asking it only while
// padding was due let those from a stretch with every layer on arrive as one charge, which
// held the next picture back for the pacer's whole 500 ms debt limit.
func TestRetransmissionsChargedEveryPicture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		frame := []byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0}
		key := BuildSuperframe([][]byte{frame, append([]byte{0x87, 0, 0, 0, 0}, make([]byte, 3500)...)})
		source := NewMemSource(&PreloadedCameras{Files: [][]Frame{{{key, 40 * time.Millisecond}}}})
		track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP9, ClockRate: 90000}, "video", "padding")
		if err != nil {
			t.Fatal(err)
		}
		binding := &probeTrackContext{packets: make(chan probeWirePacket, 100000)}
		if _, err := track.Bind(binding); err != nil {
			t.Fatal(err)
		}
		var rate atomic.Int64
		rate.Store(2_000_000) // both layers on: no padding due
		cfg := SVCConfig{NumSpatialLayers: 2, NumTemporalLayers: 1, TargetBitrateBps: 1_000_000, LayerBitratesBps: []int{100_000, 900_000}, PaddingBitrateBps: 600_000, Tuning: tuned(func(t *tuning.WebRTC) { t.Pacing.BurstInterval = 0 })}
		last := time.Now()
		cfg.Pad = func(bytes int) int {
			repaired := int(time.Since(last).Seconds() * 100_000 / 8) // 100 kbps of retransmissions
			last = time.Now()
			return max(bytes, repaired)
		}
		go SVCLoopIntoTrackUntil(ctx, log.NewRegistry(nil, nil).NewLogger("ivf", ""), track, source, cfg, func() int { return int(rate.Load()) })
		time.Sleep(4 * time.Second)
		drop := time.Now()
		rate.Store(300_000) // the top layer goes off and padding is due
		time.Sleep(2 * time.Second)
		cancel()
		synctest.Wait()
		prev, worst := drop, time.Duration(0)
		for len(binding.packets) > 0 {
			if p := <-binding.packets; p.header.Marker && p.at.After(drop) {
				worst, prev = max(worst, p.at.Sub(prev)), p.at
			}
		}
		if worst > 200*time.Millisecond {
			t.Fatalf("pictures %v apart after padding started", worst)
		}
	})
}
