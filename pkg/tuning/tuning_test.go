package tuning

import (
	"strings"
	"testing"
	"time"
)

func TestDefaultValidates(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateNamesEveryInvalidKey(t *testing.T) {
	w := Default()
	w.BandwidthEstimation.MinBitrateKbps = -1
	w.BandwidthEstimation.MaxBitrateKbps = -1
	w.BandwidthEstimation.Trendline.WindowSize = 1
	w.BandwidthEstimation.Trendline.SmoothingCoefficient = 1
	w.BandwidthEstimation.AIMD.Beta = 1.5
	w.BandwidthEstimation.Loss.MinPackets = 0
	w.Pacing.Factor = 0
	w.Pacing.BurstInterval = -time.Millisecond
	w.Retransmission.MaxNacksPerPacket = 70_000
	w.Padding.PaddingPacketBytes = 256
	w.Layers.Hysteresis = 0.9
	w.Encoder.QualityScaler.HighQP = 100
	w.Encoder.DegradationPreference = "sometimes"
	w.Pacing.PaddingDuration = 0
	w.Receiver.TimerInterval = 0
	err := w.Validate()
	if err == nil {
		t.Fatal("invalid tuning accepted")
	}
	for _, key := range []string{
		"spec.webrtc.bandwidthEstimation.minBitrateKbps",
		"spec.webrtc.bandwidthEstimation.maxBitrateKbps",
		"spec.webrtc.bandwidthEstimation.trendline.windowSize",
		"spec.webrtc.bandwidthEstimation.trendline.smoothingCoefficient",
		"spec.webrtc.bandwidthEstimation.aimd.beta",
		"spec.webrtc.bandwidthEstimation.loss.minPackets",
		"spec.webrtc.pacing.factor",
		"spec.webrtc.pacing.burstInterval",
		"spec.webrtc.retransmission.maxNacksPerPacket",
		"spec.webrtc.padding.paddingPacketBytes",
		"spec.webrtc.layers.hysteresis",
		"spec.webrtc.encoder.qualityScaler.highQP",
		"spec.webrtc.encoder.degradationPreference",
		"spec.webrtc.pacing.paddingDuration",
		"spec.webrtc.receiver.timerInterval",
	} {
		if !strings.Contains(err.Error(), key+" ") {
			t.Errorf("error does not name %s:\n%v", key, err)
		}
	}
}

func TestBounds(t *testing.T) {
	b := Default().BandwidthEstimation
	if start, minimum, maximum := b.Bounds(3_500_000); start != 3_500_000 || minimum != 0 || maximum != 1_000_000_000 {
		t.Fatalf("defaults: %d %d %d", start, minimum, maximum)
	}
	b.MaxBitrateKbps = 0
	if _, _, maximum := b.Bounds(3_500_000); maximum != 5_260_000 {
		t.Fatalf("content maximum: %d", maximum)
	}
	if _, _, maximum := b.Bounds(0); maximum != 50_000_000 {
		t.Fatalf("unknown content: max %d", maximum)
	}
	b.StartBitrateKbps, b.MinBitrateKbps, b.MaxBitrateKbps = 300, 50, 2_000
	if start, minimum, maximum := b.Bounds(3_500_000); start != 300_000 || minimum != 50_000 || maximum != 2_000_000 {
		t.Fatalf("overrides: %d %d %d", start, minimum, maximum)
	}
	b.MinBitrateKbps, b.MaxBitrateKbps = 500, 0
	if _, _, maximum := b.Bounds(100_000); maximum != 500_000 {
		t.Fatalf("maximum below minimum: %d", maximum)
	}
}

func TestOrDefault(t *testing.T) {
	if got := OrDefault(nil); *got != Default() {
		t.Fatal("nil did not give the defaults")
	}
	w := Default()
	w.Pacing.Factor = 2.5
	if got := OrDefault(&w); got != &w {
		t.Fatal("explicit tuning replaced")
	}
}
