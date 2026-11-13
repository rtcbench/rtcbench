package ivf

import (
	"math"
	"testing"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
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
