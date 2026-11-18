package ivf

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

func tuned(change func(*tuning.WebRTC)) *tuning.WebRTC {
	t := tuning.Default()
	change(&t)
	return &t
}

func pacing(factor float64, burst time.Duration) tuning.Pacing {
	p := tuning.Default().Pacing
	p.Factor, p.BurstInterval = factor, burst
	return p
}

func TestTemporalLayerID(t *testing.T) {
	tests := []struct {
		name   string
		numTL  int
		expect []uint8
	}{
		{
			name:   "1 temporal layer",
			numTL:  1,
			expect: []uint8{0, 0, 0, 0, 0, 0, 0, 0},
		},
		{
			name:   "2 temporal layers",
			numTL:  2,
			expect: []uint8{0, 1, 0, 1, 0, 1, 0, 1},
		},
		{
			name:   "3 temporal layers",
			numTL:  3,
			expect: []uint8{0, 2, 1, 2, 0, 2, 1, 2},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i, want := range tt.expect {
				got := TemporalLayerID(i, tt.numTL)
				if got != want {
					t.Errorf("frame %d: got TID=%d, want %d", i, got, want)
				}
			}
		})
	}
}

var cfg3x3 = SVCConfig{
	NumSpatialLayers:  3,
	NumTemporalLayers: 3,
	Widths:            []uint16{640, 1280, 1920},
	Heights:           []uint16{360, 720, 1080},
	TargetBitrateBps:  3_500_000,
	LayerBitratesBps:  []int{200_000, 800_000, 2_500_000},
}

func TestSplitBitrate(t *testing.T) {
	rates := SplitBitrate(3, 1_000_000, 0.55)
	if len(rates) != 3 {
		t.Fatalf("got %d rates, want 3", len(rates))
	}
	want := []int{163292, 296897, 539811}
	sum := 0
	for i, r := range rates {
		if math.Abs(float64(r-want[i])) > 2 {
			t.Errorf("layer %d: got %d, want ~%d", i, r, want[i])
		}
		sum += r
	}
	if sum != 1_000_000 {
		t.Errorf("sum: got %d, want 1000000", sum)
	}
	if got := SplitBitrate(1, 777, 0.55); len(got) != 1 || got[0] != 777 {
		t.Errorf("single layer: got %v", got)
	}
}

func TestLayerBitratesAndStartBitrates(t *testing.T) {
	if got := LayerBitrates(cfg3x3); got[0] != 200_000 || got[1] != 800_000 || got[2] != 2_500_000 {
		t.Fatalf("LayerBitrates(measured) = %v", got)
	}
	starts := LayerStartBitrates(cfg3x3)
	if starts[0] != 200_000 || starts[1] != 1_000_000 || starts[2] != 3_500_000 {
		t.Fatalf("LayerStartBitrates = %v", starts)
	}

	nominal := SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 3, TargetBitrateBps: 3_500_000}
	got := LayerBitrates(nominal)
	denominator := 1 + 0.55 + 0.55*0.55
	wantTop := int(3_500_000 / denominator)
	if math.Abs(float64(got[2]-wantTop)) > 2 {
		t.Fatalf("nominal top layer: got %d, want ~%d", got[2], wantTop)
	}
	if s := LayerStartBitrates(nominal); s[2] != 3_500_000 {
		t.Fatalf("nominal start of all layers: got %d, want 3500000", s[2])
	}
}

func TestSelectSpatialLayers(t *testing.T) {
	tests := []struct {
		name       string
		bitrateBps int
		lastActive int
		cfg        SVCConfig
		want       int
	}{
		{"undecided, plenty", 5_000_000, 0, cfg3x3, 3},
		{"undecided, just the total", 3_600_000, 0, cfg3x3, 2},
		{"undecided, below S1", 900_000, 0, cfg3x3, 1},
		{"zero bitrate still sends the base layer", 0, 0, cfg3x3, 1},
		{"tiny bitrate still sends the base layer", 50_000, 2, cfg3x3, 1},

		{"3 active stays at 3.6 Mbps", 3_600_000, 3, cfg3x3, 3},
		{"3 active drops to 2 below 3.5 Mbps", 3_400_000, 3, cfg3x3, 2},
		{"2 active stays at 1.1 Mbps", 1_100_000, 2, cfg3x3, 2},
		{"2 active drops to 1 below 1.0 Mbps", 900_000, 2, cfg3x3, 1},

		{"2 active enables 3 at 4.2 Mbps", 4_200_000, 2, cfg3x3, 3},
		{"2 active does not enable 3 at 4.19 Mbps", 4_190_000, 2, cfg3x3, 2},
		{"1 active enables 2 at 1.2 Mbps", 1_200_000, 1, cfg3x3, 2},
		{"1 active does not enable 2 at 1.19 Mbps", 1_190_000, 1, cfg3x3, 1},

		{"hysteresis 1: undecided at the total", 3_500_000, 0,
			SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 3, TargetBitrateBps: 3_500_000,
				LayerBitratesBps: []int{200_000, 800_000, 2_500_000}, Tuning: tuned(func(t *tuning.WebRTC) { t.Layers.Hysteresis = 1 })}, 3},

		{"single layer", 10_000, 0, SVCConfig{NumSpatialLayers: 1, NumTemporalLayers: 1, TargetBitrateBps: 3_500_000}, 1},
		{"no bitrate information sends all layers", 100_000, 0, SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 3}, 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := selectSpatialLayers(tt.bitrateBps, tt.cfg, tt.lastActive)
			if got != tt.want {
				t.Errorf("selectSpatialLayers(%d, last=%d) = %d; want %d", tt.bitrateBps, tt.lastActive, got, tt.want)
			}
		})
	}
}

func TestSelectLayersNeverDropsTemporalLayers(t *testing.T) {
	for _, bps := range []int{0, 50_000, 500_000, 1_500_000, 3_000_000, 5_000_000} {
		sid, tid := selectLayers(bps, cfg3x3, 0)
		if tid != 2 {
			t.Errorf("at %d bps: TID=%d, want 2 (all temporal layers)", bps, tid)
		}
		if sid > 2 {
			t.Errorf("at %d bps: SID=%d out of range", bps, sid)
		}
	}
	if sid, _ := selectLayers(5_000_000, cfg3x3, 0); sid != 2 {
		t.Errorf("at 5 Mbps: SID=%d, want 2", sid)
	}
	if sid, _ := selectLayers(500_000, cfg3x3, 0); sid != 0 {
		t.Errorf("at 500 kbps: SID=%d, want 0", sid)
	}
}

func TestSelectLayersMonotonicWhenBitrateFalls(t *testing.T) {
	active := selectSpatialLayers(5_000_000, cfg3x3, 0)
	if active != 3 {
		t.Fatalf("start: got %d layers, want 3", active)
	}
	for bps := 4_900_000; bps > 50_000; bps -= 10_000 {
		next := selectSpatialLayers(bps, cfg3x3, active)
		if next > active {
			t.Fatalf("at %d bps: layers increased from %d to %d", bps, active, next)
		}
		active = next
	}
	if active != 1 {
		t.Fatalf("at 50 kbps: got %d layers, want 1", active)
	}
}

func TestPacingRate(t *testing.T) {
	if got := newPacer(pacing(2.5, 40*time.Millisecond)).rate(3_000_000, 15_000, 40*time.Millisecond); got != 7_500_000 {
		t.Fatalf("normal frame: got %d, want 7500000", got)
	}
	if got := newPacer(pacing(2.5, 40*time.Millisecond)).rate(1_000_000, 100_000, 40*time.Millisecond); got != 2_500_000 {
		t.Fatalf("fresh keyframe should use target pacing rate: got %d, want 2500000", got)
	}
	if got := newPacer(pacing(2.5, 40*time.Millisecond)).rate(1_000_000, 100_000, 1800*time.Millisecond); got != 4_000_000 {
		t.Fatalf("aged keyframe drain rate: %d", got)
	}
	if got := newPacer(pacing(2.5, 40*time.Millisecond)).rate(1_000_000, 1000, 3*time.Second); got != 8_000_000 {
		t.Fatalf("overdue frame must remain bounded: %d", got)
	}
	if got := newPacer(tuning.Default().Pacing).rate(1_000_000, 0, 0); got != 1_100_000 {
		t.Fatalf("default factor: got %d, want 1100000", got)
	}
}

func TestPacerBurstsThenPaces(t *testing.T) {
	const rate = 7_500_000
	p := newPacer(pacing(2.5, 40*time.Millisecond))
	now := time.Unix(1_700_000_000, 0)

	sent := 0
	for i := 0; i < 31; i++ {
		if when := p.nextSendTime(now, rate); !when.Equal(now) {
			t.Fatalf("packet %d: expected immediate send, got +%v", i, when.Sub(now))
		}
		p.onSent(now, 1212, rate)
		sent += 1212
	}
	when := p.nextSendTime(now, rate)
	wantWait := time.Duration(float64(sent) * 8 / rate * float64(time.Second))
	if d := when.Sub(now); d < wantWait-time.Millisecond || d > wantWait+time.Millisecond {
		t.Fatalf("after burst budget: wait %v, want ~%v", d, wantWait)
	}

	later := now.Add(50 * time.Millisecond)
	if when := p.nextSendTime(later, rate); !when.Equal(later) {
		t.Fatalf("after drain: expected immediate send, got +%v", when.Sub(later))
	}
}

func TestPacerBurstCappedAtMaxBurstSize(t *testing.T) {
	const rate = 100_000_000
	p := newPacer(pacing(2.5, 40*time.Millisecond))
	now := time.Unix(1_700_000_000, 0)
	for i := 0; i < 52; i++ {
		p.onSent(now, 1212, rate)
	}
	if when := p.nextSendTime(now, rate); when.Equal(now) {
		t.Fatalf("expected the 63 KB burst cap to delay the next packet")
	}

	p2 := newPacer(pacing(2.5, 0))
	p2.onSent(now, 1212, rate)
	if when := p2.nextSendTime(now, rate); when.Equal(now) {
		t.Fatalf("expected pure pacing to delay the second packet")
	}
}

func runSVC(t *testing.T, cfg SVCConfig, superframe []byte, target int, d time.Duration) []probeWirePacket {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := NewMemSource(&PreloadedCameras{Files: [][]Frame{{{superframe, 40 * time.Millisecond}}}})
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP9, ClockRate: 90000}, "video", "svc")
	if err != nil {
		t.Fatal(err)
	}
	binding := &probeTrackContext{packets: make(chan probeWirePacket, 100000)}
	if _, err := track.Bind(binding); err != nil {
		t.Fatal(err)
	}
	go SVCLoopIntoTrackUntil(ctx, log.NewRegistry(nil, nil).NewLogger("ivf", ""), track, source, cfg, func() int { return target })
	time.Sleep(d)
	cancel()
	synctest.Wait()
	var packets []probeWirePacket
	for len(binding.packets) > 0 {
		packets = append(packets, <-binding.packets)
	}
	return packets
}

func maxSID(t *testing.T, packets []probeWirePacket) int {
	t.Helper()
	top := -1
	for _, p := range packets {
		var desc vp9.PayloadDescriptor
		if err := vp9.ParseVP9PayloadDescriptor(p.payload, &desc); err != nil {
			t.Fatal(err)
		}
		top = max(top, int(desc.SID))
	}
	return top
}

var threeLayerKey = BuildSuperframe([][]byte{{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0}, {0x87, 0, 0, 0, 0}, {0x87, 0, 0, 0, 0}})

func TestLayerCountFollowsTheEncoderTarget(t *testing.T) {
	cfg := SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 1, TargetBitrateBps: 3_500_000, LayerBitratesBps: []int{200_000, 800_000, 2_500_000},
		Tuning: tuned(func(t *tuning.WebRTC) { t.Layers.Hysteresis = 1 })}
	for _, tc := range []struct{ target, want int }{{1_000_000, 0}, {1_060_000, 1}, {3_600_000, 1}, {3_700_000, 2}} {
		synctest.Test(t, func(t *testing.T) {
			if got := maxSID(t, runSVC(t, cfg, threeLayerKey, tc.target, 200*time.Millisecond)); got != tc.want {
				t.Fatalf("at %d bps: top SID %d want %d", tc.target, got, tc.want)
			}
		})
	}
}

func TestHysteresisOneIsChromiumsRule(t *testing.T) {
	cfg := SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 3, TargetBitrateBps: 3_500_000, LayerBitratesBps: []int{200_000, 800_000, 2_500_000},
		Tuning: tuned(func(t *tuning.WebRTC) { t.Layers.Hysteresis = 1 })}
	starts := LayerStartBitrates(cfg)
	for bps := 0; bps <= 5_000_000; bps += 10_000 {
		for last := 0; last <= 3; last++ {
			if got, want := selectSpatialLayers(bps, cfg, last), max(1, findNumEnabledLayers(bps, starts)); bps > 0 && got != want {
				t.Fatalf("at %d bps after %d layers: %d, want SvcRateAllocator's %d", bps, last, got, want)
			}
		}
	}
}

func TestRTPStartsAtRandomValues(t *testing.T) {
	cfg := SVCConfig{NumSpatialLayers: 1, NumTemporalLayers: 1, TargetBitrateBps: 1_000_000}
	key := BuildSuperframe([][]byte{{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0}})
	var firsts []rtp.Header
	for range 2 {
		synctest.Test(t, func(t *testing.T) {
			packets := runSVC(t, cfg, key, 1_000_000, 100*time.Millisecond)
			if len(packets) < 2 {
				t.Fatal("no packets")
			}
			first := packets[0].header
			if first.SequenceNumber < 1 || first.SequenceNumber > 0x7fff {
				t.Fatalf("sequence number %d outside 1..32767", first.SequenceNumber)
			}
			if next := packets[1].header; next.SequenceNumber != first.SequenceNumber+1 || next.Timestamp != first.Timestamp+3600 {
				t.Fatalf("second packet %d/%d after %d/%d", next.SequenceNumber, next.Timestamp, first.SequenceNumber, first.Timestamp)
			}
			firsts = append(firsts, first)
		})
	}
	if firsts[0].SequenceNumber == firsts[1].SequenceNumber && firsts[0].Timestamp == firsts[1].Timestamp {
		t.Fatalf("two senders started at the same sequence number and timestamp: %+v", firsts)
	}
}

func TestPacerChargesWholePackets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		frame := make([]byte, 5000)
		copy(frame, []byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0})
		cfg := SVCConfig{NumSpatialLayers: 1, NumTemporalLayers: 1, TargetBitrateBps: 1_000_000,
			Tuning: tuned(func(t *tuning.WebRTC) { t.Pacing.BurstInterval = 0 })}
		packets := runSVC(t, cfg, BuildSuperframe([][]byte{frame}), 1_000_000, 30*time.Millisecond)
		if len(packets) < 4 {
			t.Fatalf("%d packets", len(packets))
		}
		for i := 1; i < 4; i++ {
			want := time.Duration(float64((len(packets[i-1].payload)+tuning.Default().Encoder.PacketOverheadBytes)*8) / 1_100_000 * float64(time.Second))
			if gap := packets[i].at.Sub(packets[i-1].at); gap < want || gap > want+time.Microsecond {
				t.Fatalf("packet %d %v after the previous, want %v", i, gap, want)
			}
		}
	})
}

func TestMediaQueueSizesTheWholeQueue(t *testing.T) {
	q := mediaQueue{transportOverhead: 38}
	start := time.Unix(0, 0)
	for _, at := range []time.Time{start, start, start.Add(40 * time.Millisecond), start.Add(40 * time.Millisecond)} {
		q.push(&rtp.Packet{Payload: make([]byte, 1000)}, at)
	}
	if q.bytes != 4*1038 {
		t.Fatalf("queue size %d", q.bytes)
	}
	if got := q.averageAge(start.Add(100 * time.Millisecond)); got != 80*time.Millisecond {
		t.Fatalf("average age %v want 80ms", got)
	}
	q.pop()
	q.pop()
	if got := q.averageAge(start.Add(100 * time.Millisecond)); got != 60*time.Millisecond || q.bytes != 2*1038 {
		t.Fatalf("after two leave: age %v size %d", got, q.bytes)
	}
	if got, want := newPacer(tuning.Default().Pacing).rate(100_000, q.bytes, q.averageAge(start.Add(1900*time.Millisecond))), 2*1038*8*1000/140; got != want {
		t.Fatalf("the queue's average wait sets the drain rate: %d", got)
	}
}

func familyLadder(t *testing.T) (*Ladder, string) {
	t.Helper()
	dir := t.TempDir()
	recording := filepath.Join(dir, "recording.ivf")
	writeFamilyIVF(t, recording, 64, 32, 'r', 480, 270, 800, 3000, 8000)
	ladder := filepath.Join(dir, "ladder")
	if err := os.Mkdir(ladder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFamilyIVF(t, filepath.Join(ladder, "a.ivf"), 64, 32, 'a', 480, 270, 600, 1500)
	writeFamilyIVF(t, filepath.Join(ladder, "s.ivf"), 64, 32, 's', 320, 180, 400, 1000)
	writeFamilyIVF(t, filepath.Join(ladder, "t.ivf"), 64, 32, 't', 320, 180, 500, 1200, 2400)
	l, err := LoadLadder(recording, ladder)
	if err != nil {
		t.Fatal(err)
	}
	return l, recording
}

func TestQualityScalerFollowsDegradationPreference(t *testing.T) {
	l, _ := familyLadder(t)
	for preference, scales := range map[string]bool{
		tuning.MaintainFramerate:              true,
		tuning.Balanced:                       true,
		tuning.MaintainResolution:             false,
		tuning.MaintainFramerateAndResolution: false,
	} {
		cfg := SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 3, Ladder: l, Tuning: tuned(func(t *tuning.WebRTC) { t.Encoder.DegradationPreference = preference })}
		if s := newSVCSender(nil, nil, NewMemSource(&PreloadedCameras{}), cfg, nil); (s.scaler != nil) != scales {
			t.Errorf("%s: quality scaler %v, want %v", preference, s.scaler != nil, scales)
		}
	}
}

func TestPadUpToFollowsTheResolutionFamily(t *testing.T) {
	l, recording := familyLadder(t)
	frames, err := loadOneFile(recording)
	if err != nil {
		t.Fatal(err)
	}
	cfg := SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 3, TargetBitrateBps: 2_832_000, Ladder: l, Pad: func(int) int { return 0 }}
	cfg.PaddingBitrateBps = PadUpToBitrate(cfg)
	if want := 3_398_400; cfg.PaddingBitrateBps != want {
		t.Fatalf("pad-up-to %d want %d", cfg.PaddingBitrateBps, want)
	}
	s := newSVCSender(log.NewRegistry(nil, nil).NewLogger("ivf", ""), nil, NewMemSource(&PreloadedCameras{Files: [][]Frame{frames}}), cfg, func() int { return 3_000_000 })
	now := time.Unix(0, 0)
	if _, retry, ok := s.picture(now, now); retry || !ok {
		t.Fatal("first picture failed")
	}
	s.scaler.frames, s.scaler.nextCheck = 1000, time.Time{}
	s.scaler.high = expFilter{decay: s.scaler.high.decay, value: 250, set: true}
	if _, retry, ok := s.picture(now.Add(time.Second/30), now.Add(time.Second/30)); retry || !ok {
		t.Fatal("second picture failed")
	}
	if s.family != 180 {
		t.Fatalf("the scaler did not step down: family %d", s.family)
	}
	if want := 1_180_800; s.pad.upTo != want {
		t.Fatalf("pad-up-to after the step %d want %d", s.pad.upTo, want)
	}
}

func TestLossBasedRecoveryPadsUpToTheTarget(t *testing.T) {
	padToTarget := false
	cfg := SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 3, PaddingBitrateBps: 1_000_000, Pad: func(int) int { return 0 }, PadToTarget: func() bool { return padToTarget }}
	s := newSVCSender(nil, nil, NewMemSource(&PreloadedCameras{}), cfg, func() int { return 3_000_000 })
	if got := s.padRate(3_000_000); got != 1_000_000 {
		t.Fatalf("pad rate %v outside loss recovery", got)
	}
	padToTarget = true
	if got := s.padRate(3_000_000); got != 3_000_000 {
		t.Fatalf("pad rate %v while recovering from loss", got)
	}
	off := tuning.Default()
	off.Padding.Enabled = false
	cfg.Tuning = &off
	s = newSVCSender(nil, nil, NewMemSource(&PreloadedCameras{}), cfg, func() int { return 3_000_000 })
	if got := s.padRate(3_000_000); got != 3_000_000 {
		t.Fatalf("pad rate %v with padding.enabled false while recovering from loss", got)
	}
	padToTarget = false
	if got := s.padRate(3_000_000); got != 0 {
		t.Fatalf("pad rate %v with padding.enabled false", got)
	}
}
