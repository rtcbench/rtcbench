package gcc

import (
	"errors"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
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
		if media, repair := e.SendCounts(); media != 0 || repair != 0 || e.repaired != 0 || len(e.history) != 0 || len(e.sent) != 0 {
			t.Fatalf("write error %v charged media=%d repair=%d history=%d sent=%d", writeErr, media, repair, len(e.history), len(e.sent))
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

func TestFeedbackRTTFollowsChangedPath(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 5_000_000)
	defer e.Close()
	now := e.epoch
	feedback := &rtcp.TransportLayerCC{PacketStatusCount: 2,
		PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: 1, RunLength: 2}},
		RecvDeltas:   []*rtcp.RecvDelta{{Delta: 250}, {Delta: 250}}}
	sample := func(age time.Duration) {
		e.history[0] = sentPacket{sent: now.Add(-age - 100*time.Millisecond)}
		e.history[1] = sentPacket{sent: now.Add(-age)}
		if err := e.feedback(now, feedback); err != nil {
			t.Fatal(err)
		}
	}
	for range 20 {
		sample(10 * time.Millisecond)
	}
	if e.rtt > 12*time.Millisecond {
		t.Fatalf("RTT did not fall: %s", e.rtt)
	}
	for range 20 {
		sample(200 * time.Millisecond)
	}
	if e.rtt < 190*time.Millisecond || e.rtt > 200*time.Millisecond {
		t.Fatalf("RTT did not rise toward the per-report minimum: %s", e.rtt)
	}
	e.hasRTT, e.rtt = true, 50*time.Millisecond
	sample(time.Second)
	if e.rtt != 50*time.Millisecond {
		t.Fatal("TWCC replaced the RTCP RTT")
	}
}

func TestSustainedNormalDeliveryReleasesStaleCapacity(t *testing.T) {
	for _, usage := range []string{"normal", "overuse", "underuse"} {
		t.Run(usage, func(t *testing.T) {
			e, _ := NewBandwidthEstimator(2_000_000, 5_000_000)
			defer e.Close()
			e.capacity = 2_000_000
			for second := 1; second <= 15; second++ {
				now := e.epoch.Add(time.Duration(second) * time.Second)
				e.usage, e.throughput = usage, e.target
				e.sent = []ratePoint{{int64(second)*1e6 - 500_000, 0}, {int64(second) * 1e6, int(e.target / 16)}}
				e.update(now)
			}
			if usage == "normal" {
				if e.capacity != 0 || e.target < 3_500_000 {
					t.Fatalf("capacity=%v target=%v", e.capacity, e.target)
				}
			} else if e.capacity == 0 {
				t.Fatal("released capacity without sustained normal delivery")
			}
		})
	}
}
