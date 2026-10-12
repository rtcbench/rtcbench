package gcc

import (
	"math"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
)

func TestEstimatorFeedbackWrapUnknownAndDuplicate(t *testing.T) {
	e, err := NewBandwidthEstimator(2_000_000, 5_000_000)
	if err != nil {
		t.Fatal(err)
	}
	now := e.epoch
	e.nextTransport = 65535
	e.now = func() time.Time { return now }
	w := e.AddStream(&interceptor.StreamInfo{RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{ID: 3, URI: sdp.TransportCCURI}}}, interceptor.RTPWriterFunc(func(_ *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) { return len(p), nil }))
	for _, seq := range []uint16{65535, 0} {
		h := &rtp.Header{Version: 2, SequenceNumber: seq}
		if _, err := w.Write(h, make([]byte, 100), nil); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Millisecond)
	}
	fb := &rtcp.TransportLayerCC{BaseSequenceNumber: 65534, PacketStatusCount: 3, ReferenceTime: 0xffffff,
		PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: 1, RunLength: 3}},
		RecvDeltas:   []*rtcp.RecvDelta{{Delta: 250}, {Delta: 500}, {Delta: 750}}}
	if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
		t.Fatal(err)
	}
	if len(e.received) != 2 || e.received[0].at != int64(0xffffff)*64000+750 || e.received[1].at-e.received[0].at != 750 {
		t.Fatalf("unknown packet delta or sequence wrap mishandled: %+v", e.received)
	}
	if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
		t.Fatal(err)
	}
	if len(e.received) != 2 || len(e.history) != 0 {
		t.Fatal("duplicate feedback counted twice")
	}
	fb.ReferenceTime = 1
	if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
		t.Fatal(err)
	}
	if e.refTime != 1<<24|1 {
		t.Fatalf("reference timestamp wrap: %d", e.refTime)
	}
}

func TestEstimatorRejectsTruncatedFeedbackWithoutConsumingHistory(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	e.history[3] = sentPacket{sent: time.Now(), size: 100}
	fb := &rtcp.TransportLayerCC{BaseSequenceNumber: 3, PacketStatusCount: 1, PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: 1, RunLength: 1}}}
	err := e.WriteRTCP([]rtcp.Packet{fb}, nil)
	if _, ok := e.history[3]; err == nil || !ok {
		t.Fatalf("invalid feedback consumed history: err=%v", err)
	}
}

func TestEstimatorAcceptsLateTWCCReceptionOnce(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	e.history[3] = sentPacket{sent: time.Now(), size: 100}
	fb := &rtcp.TransportLayerCC{BaseSequenceNumber: 3, PacketStatusCount: 1, ReferenceTime: 1, PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{RunLength: 1}}}
	for range 2 {
		if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := e.history[3]; e.lossTotal != 1 || !ok {
		t.Fatal("repeated missing status lost history or double-counted loss")
	}
	fb.PacketChunks = []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: 1, RunLength: 1}}
	fb.RecvDeltas = []*rtcp.RecvDelta{{Delta: 250}}
	for range 2 {
		if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if e.lossReceived != 1 || e.lossTotal != 1 || len(e.received) != 1 || len(e.history) != 0 {
		t.Fatalf("late arrival did not correct missing status once: received=%d total=%d samples=%d", e.lossReceived, e.lossTotal, len(e.received))
	}
}

func TestEstimatorHistoryExpiresWithoutPacketFeedback(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	if len(e.history) != 0 {
		t.Fatal("new estimator reserves packet history")
	}
	now := e.epoch
	e.now = func() time.Time { return now }
	e.history[3] = sentPacket{sent: now.Add(-10*time.Second - time.Nanosecond)}
	e.history[4] = sentPacket{sent: now.Add(-10 * time.Second), reported: true}
	if err := e.WriteRTCP(nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.history[4]; len(e.history) != 1 || !ok {
		t.Fatalf("history expiry removed the 10-second boundary or retained old packets: %v", e.history)
	}
	now = now.Add(time.Nanosecond)
	if err := e.WriteRTCP(nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(e.history) != 0 {
		t.Fatal("missing packet survived history expiry")
	}
}

func TestTrendlineRespondsToQueueGrowthAndClearing(t *testing.T) {
	e, _ := NewBandwidthEstimator(3_500_000, 5_260_000)
	var sent, arrived int64
	for i := 0; i < 200; i++ {
		sent += 10_000
		arrived += 10_000
		e.addArrival(sent, arrived)
	}
	if e.usage != "normal" || e.threshold != 6 {
		t.Fatalf("stable arrivals: %+v", e.GetStats())
	}
	detected := false
	for i := 0; i < 200; i++ {
		sent += 10_000
		arrived += 12_000
		e.addArrival(sent, arrived)
		detected = detected || e.usage == "overuse"
	}
	if !detected {
		t.Fatalf("growing queue not detected: %+v", e.GetStats())
	}
	for i := 0; i < 300; i++ {
		sent += 10_000
		arrived += 10_000
		e.addArrival(sent, arrived)
	}
	if e.usage != "normal" || e.threshold > 8 {
		t.Fatalf("threshold did not recover: %+v", e.GetStats())
	}
}

func TestAIMDThroughputBoundAndApplicationLimitedHold(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 5_000_000)
	now := e.epoch.Add(time.Second)
	e.lastControl = now.Add(-time.Second)
	for i := 0; i <= 50; i++ {
		e.received = append(e.received, ratePoint{int64(i) * 10_000, 1250})
		e.sent = append(e.sent, ratePoint{500_000 + int64(i)*10_000, 1250})
	}
	e.update(now)
	if e.target <= 1_000_000 || e.target > 1_510_000 {
		t.Fatalf("unbounded increase: %f", e.target)
	}
	e.target = 2_000_000
	e.lastControl = now.Add(-time.Second)
	e.update(now)
	if e.target != 2_000_000 || e.state != "hold" {
		t.Fatalf("application limited increase: %+v", e.GetStats())
	}
	e.usage = "overuse"
	e.lastControl = now.Add(-time.Second)
	e.update(now)
	if math.Abs(e.target-850_000) > 1 {
		t.Fatalf("decrease was not .85 throughput: %f", e.target)
	}
}

func TestNearCapacityAdditiveIncreaseResponseTime(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rtt      time.Duration
		elapsed  time.Duration
		increase float64
	}{
		{"zero_rtt", 0, time.Second, 48_000},
		{"short_rtt", 100 * time.Millisecond, time.Second, 24_000},
		{"above_floor", time.Second, time.Second, 4363.636363636364},
		{"floor_boundary", 1100 * time.Millisecond, time.Second, 4_000},
		{"below_floor", 1500 * time.Millisecond, time.Second, 4_000},
		{"half_second", 100 * time.Millisecond, 500 * time.Millisecond, 12_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const initial = 288_000
			e, err := NewBandwidthEstimator(initial, 5_000_000)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			now := e.epoch.Add(time.Second)
			e.lastControl, e.rtt = now.Add(-tc.elapsed), tc.rtt
			e.capacity, e.throughput, e.usage = initial, initial, "normal"
			e.sent = []ratePoint{{500_000, 1200}, {1_000_000, initial / 16}}
			e.update(now)
			if want := initial + tc.increase; math.Abs(e.target-want) > 1e-6 || e.state != "increase" {
				t.Fatalf("target=%f state=%s, want=%f", e.target, e.state, want)
			}
		})
	}
}

func TestThroughputAboveLinkCapacityRestoresMultiplicativeIncrease(t *testing.T) {
	const capacity = 1_000_000
	// Upper bound = 1000 + 3*sqrt(0.4*1000) kbps.
	bound := capacity + 3000*math.Sqrt(400)
	for _, tc := range []struct {
		throughput float64
		want       float64
	}{
		{bound, capacity + 4_000},
		{bound + 1, capacity * 1.08},
	} {
		e, err := NewBandwidthEstimator(capacity, 5_000_000)
		if err != nil {
			t.Fatal(err)
		}
		now := e.epoch.Add(time.Second)
		e.lastControl, e.rtt = now.Add(-time.Second), time.Second
		e.capacity, e.throughput, e.usage = capacity, tc.throughput, "normal"
		e.sent = []ratePoint{{500_000, 1200}, {1_000_000, capacity / 16}}
		e.update(now)
		if math.Abs(e.target-tc.want) > 1e-3 {
			t.Fatalf("throughput=%f target=%f want=%f", tc.throughput, e.target, tc.want)
		}
		e.Close()
	}
}

func TestEstimatorCloseAndCallbackReentry(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 5_000_000)
	called := false
	e.OnTargetBitrateChange(func(rate int) {
		called = true
		if e.GetTargetBitrate() != rate {
			t.Error("callback and estimator rates differ")
		}
	})
	if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 500_000}}, nil); err != nil {
		t.Fatal(err)
	}
	if !called || e.GetTargetBitrate() != 500_000 {
		t.Fatal("REMB cap did not invoke callback")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if e.WriteRTCP(nil, nil) == nil {
		t.Fatal("feedback accepted after close")
	}
	w := e.AddStream(&interceptor.StreamInfo{}, interceptor.RTPWriterFunc(func(_ *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
		t.Fatal("write after close")
		return 0, nil
	}))
	if _, err := w.Write(&rtp.Header{}, nil, nil); err == nil {
		t.Fatal("media accepted after close")
	}
}

func TestEstimatorREMBRemainsACapAlongsideTWCC(t *testing.T) {
	e, _ := NewBandwidthEstimator(3_500_000, 5_260_000)
	e.hasRef = true
	if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 2_000_000}}, nil); err != nil {
		t.Fatal(err)
	}
	e.target = 3_000_000
	if err := e.WriteRTCP(nil, nil); err != nil {
		t.Fatal(err)
	}
	if e.GetTargetBitrate() != 2_000_000 {
		t.Fatal("TWCC escaped the publisher REMB cap")
	}
	if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 4_000_000}}, nil); err != nil {
		t.Fatal(err)
	}
	if e.GetTargetBitrate() != 2_000_000 || e.maximum != 5_260_000 {
		t.Fatal("raising REMB should only allow subsequent probing, without changing configured maximum")
	}
	if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: float32(math.NaN())}}, nil); err != nil {
		t.Fatal(err)
	}
	if e.rembLimit != 4_000_000 {
		t.Fatal("invalid REMB replaced valid cap")
	}
}

func TestEstimatorREMBOnlyRecovery(t *testing.T) {
	e, _ := NewBandwidthEstimator(3_500_000, 5_260_000)
	for _, rate := range []int{2_000_000, 4_000_000, 8_000_000} {
		if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: float32(rate)}}, nil); err != nil {
			t.Fatal(err)
		}
		if e.GetTargetBitrate() != min(rate, 5_260_000) {
			t.Fatalf("REMB-only estimate did not track receiver recovery: %d", e.GetTargetBitrate())
		}
	}
}

func TestEstimatorConsumesEachLossWindowOnce(t *testing.T) {
	e, _ := NewBandwidthEstimator(2_000_000, 5_000_000)
	now := e.epoch.Add(time.Second)
	e.lastControl, e.lossStart = now.Add(-time.Second), now.Add(-time.Second)
	e.lossTotal, e.lossReceived = 100, 80
	for i := 0; i <= 50; i++ {
		e.received = append(e.received, ratePoint{int64(i) * 10_000, 1250})
		e.sent = append(e.sent, ratePoint{500_000 + int64(i)*10_000, 1250})
	}
	e.update(now)
	e.update(now.Add(100 * time.Millisecond))
	if e.target != 1_800_000 {
		t.Fatalf("stale loss window applied again: %f", e.target)
	}
}

func TestOutOfOrderArrivalDoesNotMoveRateWindowBackwards(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	e.received = []ratePoint{{at: 1_000_000, bytes: 1000}, {at: 1_100_000, bytes: 1000}, {at: 200_000, bytes: 10000}}
	e.update(e.epoch.Add(time.Second))
	if len(e.received) != 2 || e.throughput != 80_000 {
		t.Fatalf("late feedback corrupted arrival window: rate=%f points=%v", e.throughput, e.received)
	}
}

func TestModerateLossDoesNotHoldDelayBasedIncrease(t *testing.T) {
	e, err := NewBandwidthEstimator(1_000_000, 5_000_000)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	now := e.epoch.Add(time.Second)
	e.lastControl, e.rtt = now.Add(-time.Second), 100*time.Millisecond
	e.throughput, e.usage, e.loss = 1_000_000, "normal", .05
	e.sent = []ratePoint{{500_000, 1200}, {1_000_000, 1_000_000 / 16}}
	e.update(now)
	if e.state != "increase" || math.Abs(e.target-1_080_000) > 1e-3 {
		t.Fatalf("5%% loss held the increase: target=%f state=%s", e.target, e.state)
	}
}
