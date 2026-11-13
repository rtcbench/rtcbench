package ivf

import (
	"testing"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func TestPadUpToBitrateFollowsPaddingTuning(t *testing.T) {
	cfg := SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 3, TargetBitrateBps: 2_500_000, LayerBitratesBps: []int{200_000, 800_000, 1_500_000}}
	starts := LayerStartBitrates(cfg)
	if got, want := PadUpToBitrate(cfg), int(1.2*float64(starts[2])+.5); got != want {
		t.Fatalf("default pad-up-to %d, want %d", got, want)
	}
	cfg.Tuning = tuned(func(t *tuning.WebRTC) { t.Padding.PadUpToFactor = 1.5 })
	if got, want := PadUpToBitrate(cfg), int(1.5*float64(starts[2])+.5); got != want {
		t.Fatalf("tuned pad-up-to %d, want %d", got, want)
	}
	cfg.Tuning = tuned(func(t *tuning.WebRTC) { t.Padding.Enabled = false })
	if got := PadUpToBitrate(cfg); got != 0 {
		t.Fatalf("padding disabled but pad-up-to %d", got)
	}
}

func TestLayerBitratesUseTunedSpatialScaling(t *testing.T) {
	cfg := SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 3, TargetBitrateBps: 1_000_000}
	cfg.Tuning = tuned(func(t *tuning.WebRTC) { t.Layers.SpatialRateScaling = 0.8 })
	got, want := LayerBitrates(cfg), SplitBitrate(3, 1_000_000, 0.8)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
