package gcc

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func TestFailedWritesDoNotSpendBandwidth(t *testing.T) {
	for _, writeErr := range []error{nil, errors.New("closed")} {
		e, _ := NewBandwidthEstimator(1_000_000, 5_000_000)
		accept := false
		writer := e.AddStream(&interceptor.StreamInfo{
			SSRC: 1, SSRCRetransmission: 2,
			RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{ID: 3, URI: sdp.TransportCCURI}},
		}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			if accept {
				return h.MarshalSize() + len(p), nil
			}
			return 0, writeErr
		}))
		for _, ssrc := range []uint32{1, 2} {
			_, _ = writer.Write(&rtp.Header{Version: 2, SSRC: ssrc}, make([]byte, 100), nil)
		}
		if media, repair := e.SendCounts(); media != 0 || repair != 0 || e.repaired != 0 || e.history.pending() != 0 || len(e.sent.points) != 0 {
			t.Fatalf("write error %v charged media=%d repair=%d history=%d sent=%d", writeErr, media, repair, e.history.pending(), len(e.sent.points))
		}
		accept = true
		if _, err := writer.Write(&rtp.Header{Version: 2, SSRC: 1}, make([]byte, 100), nil); err != nil {
			t.Fatal(err)
		}
		if media, repair := e.SendCounts(); media == 0 || repair != 0 {
			t.Fatalf("retry of unsent media was counted as repair: media=%d repair=%d", media, repair)
		}
		e.Close()
	}
}

func TestTransportFeedbackKeepsInitialRTTUntilReceiverReport(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 5_000_000)
	defer e.Close()
	now := e.epoch.Add(time.Second)
	e.now = func() time.Time { return now }
	for seq := range int64(20) {
		e.remember(seq, now.Add(-10*time.Millisecond), 100)
	}
	feedback := received(0, make([]int64, 20)...)
	if err := e.WriteRTCP([]rtcp.Packet{feedback}, nil); err != nil {
		t.Fatal(err)
	}
	if e.aimd.rtt != 200*time.Millisecond || e.hasRTT || e.measuredRTT() != 0 {
		t.Fatalf("transport feedback moved the RTT: aimd=%v measured=%v", e.aimd.rtt, e.measuredRTT())
	}
}

func TestSustainedNormalDeliveryReleasesStaleCapacity(t *testing.T) {
	for _, tc := range []struct {
		usage    string
		stale    time.Duration
		released bool
	}{
		{"normal", 5 * time.Second, true},
		{"overuse", 5 * time.Second, false},
		{"underuse", 5 * time.Second, false},
		{"normal", 0, false},
	} {
		t.Run(fmt.Sprintf("%s_%v", tc.usage, tc.stale), func(t *testing.T) {
			w := tuning.Default()
			w.BandwidthEstimation.AIMD.StaleCapacityAfter = tc.stale
			e, _ := NewTunedBandwidthEstimator(&w, 2_000_000, 5_000_000)
			defer e.Close()
			e.aimd.capacity = linkCapacity{estimate: 2_000, deviation: .4, valid: true}
			for second := 1; second <= 15; second++ {
				now := e.epoch.Add(time.Duration(second) * time.Second)
				e.usage, e.acked, e.hasAcked = tc.usage, 2_000_000, true
				e.sent.add(now.Add(-400*time.Millisecond).Sub(e.epoch).Microseconds(), 0, time.Second.Microseconds())
				e.sent.add(now.Sub(e.epoch).Microseconds(), int(e.target/20), time.Second.Microseconds())
				e.updateDelayBased(now)
			}
			if e.aimd.capacity.valid == tc.released {
				t.Fatalf("capacity=%+v rate=%v", e.aimd.capacity, e.aimd.rate)
			}
			if tc.released != (e.aimd.rate >= 3_000_000) && tc.usage == "normal" {
				t.Fatalf("released=%v but rate=%v", tc.released, e.aimd.rate)
			}
		})
	}
}

func TestApplicationLimitedHoldAndZeroDisablesIt(t *testing.T) {
	for _, ratio := range []float64{.7, 0} {
		w := tuning.Default()
		w.BandwidthEstimation.AIMD.ApplicationLimitedRatio = ratio
		e, _ := NewTunedBandwidthEstimator(&w, 2_000_000, 5_000_000)
		now := e.epoch.Add(time.Second)
		e.usage, e.acked, e.hasAcked = "normal", 2_000_000, true
		e.aimd.state, e.aimd.lastChange = "increase", now.Add(-time.Second)
		e.sent.add(now.Add(-400*time.Millisecond).Sub(e.epoch).Microseconds(), 0, time.Second.Microseconds())
		e.sent.add(now.Sub(e.epoch).Microseconds(), 25_000, time.Second.Microseconds())
		e.updateDelayBased(now)
		if held := e.aimd.rate == 2_000_000; held != (ratio > 0) {
			t.Fatalf("ratio %v: sending 500 kbps of a 2 Mbps target gave %v", ratio, e.aimd.rate)
		}
		e.Close()
	}
}
