package gcc

import (
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func TestTunedEstimatorUsesBoundsAndInitialRTT(t *testing.T) {
	w := tuning.Default()
	w.BandwidthEstimation.MinBitrateKbps = 300
	w.BandwidthEstimation.InitialRTT = 50 * time.Millisecond
	e, err := NewTunedBandwidthEstimator(&w, 100_000, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if e.target != 300_000 || e.aimd.rtt != 50*time.Millisecond || e.minimum != 300_000 {
		t.Fatalf("target %.0f rtt %v minimum %.0f", e.target, e.aimd.rtt, e.minimum)
	}
	if _, err := NewTunedBandwidthEstimator(&w, 100_000, 200_000); err == nil {
		t.Fatal("maximum below the tuned minimum accepted")
	}
}

func TestTunedPaddingSizes(t *testing.T) {
	large := &rtp.Packet{Header: rtp.Header{SSRC: 1, SequenceNumber: 7}, Payload: make([]byte, 1000)}
	p := tuning.Default().Padding
	p.MinPayloadPaddingBytes, p.PaddingPacketBytes = 5000, 100
	packets := paddingPackets(large, paddingStream{ssrc: 2, payloadType: 99}, 1000, p)
	if len(packets) != 10 {
		t.Fatalf("got %d packets, want 10 padding-only packets", len(packets))
	}
	for _, packet := range packets {
		if !packet.Header.Padding || packet.Header.PaddingSize != 100 || len(packet.Payload) != 0 || packet.Header.SSRC != 2 {
			t.Fatalf("unexpected packet %+v", packet.Header)
		}
	}
}

func TestTunedTrendline(t *testing.T) {
	b := tuning.Default().BandwidthEstimation
	b.Trendline.WindowSize, b.Trendline.InitialThresholdMs = 5, 20
	e := newDelayEstimator(b)
	if e.threshold != 20 {
		t.Fatalf("threshold %v", e.threshold)
	}
	for i := 1; i <= 5; i++ {
		e.addDelay(5, 5+float64(i), int64(i)*5_000)
	}
	if len(e.delayWindow) != 5 || e.trend <= 0 {
		t.Fatalf("window %d trend %v", len(e.delayWindow), e.trend)
	}
}
