package gcc

import (
	"math"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func (e *BandwidthEstimator) remember(seq int64, sent time.Time, size int) {
	e.history.add(seq, sentPacket{sent: sent.Sub(e.epoch), size: size}, e.cfg.BandwidthEstimation.FeedbackHistory)
}

func received(base uint16, deltas ...int64) *rtcp.TransportLayerCC {
	fb := &rtcp.TransportLayerCC{BaseSequenceNumber: base, PacketStatusCount: uint16(len(deltas)),
		PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: rtcp.TypeTCCPacketReceivedSmallDelta, RunLength: uint16(len(deltas))}}}
	for _, d := range deltas {
		fb.RecvDeltas = append(fb.RecvDeltas, &rtcp.RecvDelta{Type: rtcp.TypeTCCPacketReceivedSmallDelta, Delta: d})
	}
	return fb
}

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
	fb := received(65534, 250, 500, 750)
	fb.ReferenceTime = 0xffffff
	if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
		t.Fatal(err)
	}
	window := e.throughput.window[e.throughput.head:]
	if len(window) != 2 || window[0].seq != 65535 || window[1].seq != 65536 || window[0].recv != int64(0xffffff)*64000 || window[1].recv-window[0].recv != 1000 {
		t.Fatalf("unknown packet, sequence wrap or millisecond receive time mishandled: %+v", window)
	}
	if window[1].sent-window[0].sent != 1000 {
		t.Fatalf("send times not in whole milliseconds: %+v", window)
	}
	if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
		t.Fatal(err)
	}
	if len(e.throughput.window[e.throughput.head:]) != 2 || e.history.pending() != 0 {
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
	e.remember(3, time.Now(), 100)
	fb := &rtcp.TransportLayerCC{BaseSequenceNumber: 3, PacketStatusCount: 1, PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: 1, RunLength: 1}}}
	err := e.WriteRTCP([]rtcp.Packet{fb}, nil)
	if err == nil || e.history.get(3) == nil {
		t.Fatalf("invalid feedback consumed history: err=%v", err)
	}
}

func TestEstimatorAcceptsLateTWCCReceptionOnce(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	e.remember(3, time.Now(), 100)
	fb := &rtcp.TransportLayerCC{BaseSequenceNumber: 3, PacketStatusCount: 1, ReferenceTime: 1, PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{RunLength: 1}}}
	for range 2 {
		if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if e.history.get(3) == nil || e.transportFed {
		t.Fatal("a packet reported lost left the history or fed the estimator")
	}
	late := received(3, 250)
	late.ReferenceTime = 1
	for range 2 {
		if err := e.WriteRTCP([]rtcp.Packet{late}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.throughput.window[e.throughput.head:]) != 1 || e.history.pending() != 0 {
		t.Fatal("late arrival was not used exactly once")
	}
}

func TestSendHistoryKeepsSixtySecondsByUnwrappedSequence(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	for seq := int64(0); seq < 65538; seq++ {
		e.remember(seq, e.epoch.Add(time.Duration(seq)*time.Second*59/65537), 100)
	}
	e.nextTransport = 65538
	if e.history.get(1) == nil || e.history.get(65537) == nil {
		t.Fatal("packets 2^16 apart within 60 s collided")
	}
	if err := e.WriteRTCP([]rtcp.Packet{received(1, 250)}, nil); err != nil {
		t.Fatal(err)
	}
	if e.history.get(65537) != nil || e.history.get(1) == nil {
		t.Fatal("feedback did not resolve to the newest packet with that sequence number")
	}
	e.remember(65538, e.epoch.Add(60*time.Second), 100)
	if e.history.get(0) == nil {
		t.Fatal("packet expired at exactly 60 s")
	}
	e.remember(65539, e.epoch.Add(60*time.Second+time.Nanosecond), 100)
	if e.history.get(0) != nil || e.history.get(1) == nil {
		t.Fatal("history did not expire packets older than 60 s")
	}
}

func TestTrendlineRespondsToQueueGrowthAndClearing(t *testing.T) {
	e, _ := NewBandwidthEstimator(3_500_000, 5_260_000)
	var sent, arrived int64
	for i := 0; i < 200; i++ {
		sent += 10_000
		arrived += 10_000
		e.addArrival(sent, arrived, arrived)
	}
	if e.usage != "normal" || e.threshold != 6 {
		t.Fatalf("stable arrivals: %+v", e.GetStats())
	}
	detected := false
	for i := 0; i < 200; i++ {
		sent += 10_000
		arrived += 12_000
		e.addArrival(sent, arrived, arrived)
		detected = detected || e.usage == "overuse"
	}
	if !detected {
		t.Fatalf("growing queue not detected: %+v", e.GetStats())
	}
	for i := 0; i < 300; i++ {
		sent += 10_000
		arrived += 10_000
		e.addArrival(sent, arrived, arrived)
	}
	if e.usage != "normal" || e.threshold > 8 {
		t.Fatalf("threshold did not recover: %+v", e.GetStats())
	}
}

func testAIMD(t *testing.T, rate float64, change func(*tuning.AIMD)) aimdRateControl {
	t.Helper()
	cfg := tuning.Default().BandwidthEstimation.AIMD
	if change != nil {
		change(&cfg)
	}
	return newAIMDRateControl(&cfg, rate, congestionControllerMinBitrate, 200*time.Millisecond)
}

func TestAIMDIncreaseIsBoundByAcknowledgedThroughput(t *testing.T) {
	now := time.Unix(100, 0)
	a := testAIMD(t, 1_000_000, nil)
	a.state, a.lastChange = "increase", now.Add(-time.Second)
	a.update("normal", 1_000_000, true, now, false, false)
	if math.Abs(a.rate-1_080_000) > 1e-6 {
		t.Fatalf("multiplicative increase: %f", a.rate)
	}
	a.rate, a.lastChange = 2_000_000, now
	a.update("normal", 1_000_000, true, now.Add(time.Second), false, false)
	if a.rate != 2_000_000 {
		t.Fatalf("increase above 1.5 x throughput + 10 kbps: %f", a.rate)
	}
	a.rate, a.lastChange = 1_400_000, now
	a.update("normal", 1_000_000, true, now.Add(time.Second), false, false)
	if a.rate != 1_510_000 {
		t.Fatalf("increase not limited to 1.5 x throughput + 10 kbps: %f", a.rate)
	}
	a.rate = 1_000_000
	a.update("normal", 0, false, now.Add(2*time.Second), false, false)
	if a.rate != 1_080_000 || a.latestThroughput != 1_000_000 {
		t.Fatalf("increase without a new throughput did not use the last one: %f", a.rate)
	}
}

func TestAIMDStateMachineHoldsAfterADecrease(t *testing.T) {
	now := time.Unix(100, 0)
	a := testAIMD(t, 1_000_000, nil)
	a.update("normal", 1_000_000, true, now, false, false)
	if a.state != "increase" || a.rate != 1_001_000 {
		t.Fatalf("hold to increase must restart the clock: state=%s rate=%f", a.state, a.rate)
	}
	a.update("overuse", 900_000, true, now.Add(time.Second), false, false)
	if a.state != "hold" || math.Abs(a.rate-760_000) > 1e-6 || !a.lastChange.Equal(now.Add(time.Second)) {
		t.Fatalf("decrease: state=%s rate=%f", a.state, a.rate)
	}
	cut := a.rate
	a.update("underuse", 900_000, true, now.Add(2*time.Second), false, false)
	if a.state != "hold" || a.rate != cut {
		t.Fatalf("underuse changed the rate: %f", a.rate)
	}
}

func TestOveruseCutUsesThroughputLessFiveKbpsAndCapacityFallback(t *testing.T) {
	now := time.Unix(100, 0)
	a := testAIMD(t, 1_200_000, nil)
	a.update("overuse", 1_000_000, true, now, false, false)
	if math.Abs(a.rate-845_000) > 1e-6 {
		t.Fatalf("cut = %f, want 0.85 x 1 Mbps - 5 kbps", a.rate)
	}
	b := testAIMD(t, 900_000, nil)
	b.update("overuse", 1_100_000, true, now, false, false)
	if b.rate != 900_000 {
		t.Fatalf("cut above the estimate without a capacity changed it to %f", b.rate)
	}
	c := testAIMD(t, 900_000, nil)
	c.capacity = linkCapacity{estimate: 1_000, deviation: .4, valid: true}
	c.update("overuse", 1_100_000, true, now, false, false)
	if math.Abs(c.rate-850_000) > 1e-6 {
		t.Fatalf("cut above the estimate with a known capacity: %f, want 0.85 x capacity", c.rate)
	}
	d := testAIMD(t, 10_000, nil)
	d.minimum = 0
	d.update("overuse", 5_000, true, now, false, false)
	if math.Abs(d.rate-4_250) > 1e-6 {
		t.Fatalf("5 kbps taken off a cut of 5 kbps or less: %f", d.rate)
	}
}

func TestReductionIntervalIsRTTClampedSinceLastChange(t *testing.T) {
	now := time.Unix(100, 0)
	for _, tc := range []struct {
		rtt, since time.Duration
		want       bool
	}{
		{50 * time.Millisecond, 49 * time.Millisecond, false},
		{50 * time.Millisecond, 50 * time.Millisecond, true},
		{time.Millisecond, 9 * time.Millisecond, false},
		{time.Millisecond, 10 * time.Millisecond, true},
		{time.Second, 199 * time.Millisecond, false},
		{time.Second, 200 * time.Millisecond, true},
	} {
		a := testAIMD(t, 1_000_000, nil)
		a.rtt, a.lastChange = tc.rtt, now.Add(-tc.since)
		if got := a.timeToReduceFurther(now, 900_000); got != tc.want {
			t.Errorf("rtt=%v since=%v: %v", tc.rtt, tc.since, got)
		}
	}
	a := testAIMD(t, 1_000_000, nil)
	a.lastChange = now
	if a.timeToReduceFurther(now, 500_000) || !a.timeToReduceFurther(now, 499_999) {
		t.Fatal("throughput below half the estimate must allow an immediate cut")
	}
	a.lastChange = time.Time{}
	if !a.timeToReduceFurther(now, 900_000) {
		t.Fatal("first cut was delayed")
	}
}

func TestLinkCapacityAveragesOveruseThroughput(t *testing.T) {
	cfg := tuning.Default().BandwidthEstimation.AIMD
	c := linkCapacity{deviation: cfg.CapacityMinDeviation}
	c.update(1_000_000, &cfg)
	if c.estimate != 1000 || c.deviation != .4 {
		t.Fatalf("first sample: %+v", c)
	}
	c.update(2_000_000, &cfg)
	if math.Abs(c.estimate-1050) > 1e-9 || c.deviation != 2.5 {
		t.Fatalf("second sample: %+v", c)
	}
	if want := (1050 + 3*math.Sqrt(2.5*1050)) * 1000; math.Abs(c.upper(&cfg)-want) > 1e-3 {
		t.Fatalf("upper bound %f want %f", c.upper(&cfg), want)
	}
	if want := (1050 - 3*math.Sqrt(2.5*1050)) * 1000; math.Abs(c.lower(&cfg)-want) > 1e-3 {
		t.Fatalf("lower bound %f want %f", c.lower(&cfg), want)
	}
	c = linkCapacity{deviation: .4}
	c.update(1_000_000, &cfg)
	c.update(1_010_000, &cfg)
	if math.Abs(c.estimate-1000.5) > 1e-9 || math.Abs(c.deviation-.4) > 1e-12 {
		t.Fatalf("deviation floor: %+v", c)
	}
	a := testAIMD(t, 1_000_000, nil)
	a.capacity = linkCapacity{estimate: 2_000, deviation: .4, valid: true}
	a.update("overuse", 1_000_000, true, time.Unix(100, 0), false, false)
	if a.capacity.estimate != 1_000 {
		t.Fatalf("throughput below the lower bound did not reset the capacity: %+v", a.capacity)
	}
}

func TestOveruseBeforeAcknowledgedRateHalvesEstimate(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 5_000_000)
	now := e.epoch.Add(time.Second)
	e.usage = "overuse"
	e.updateDelayBased(now)
	if e.aimd.rate != 500_000 || e.delayLimit != 500_000 || e.target != 500_000 {
		t.Fatalf("first overuse without throughput: %+v", e.GetStats())
	}
	e.updateDelayBased(now.Add(time.Millisecond))
	if e.aimd.rate != 250_000 {
		t.Fatalf("not halved again on the next feedback: %f", e.aimd.rate)
	}
	e.acked, e.hasAcked = 240_000, true
	e.updateDelayBased(now.Add(2 * time.Millisecond))
	if e.aimd.rate != 250_000 {
		t.Fatalf("cut within the reduction interval once a throughput exists: %f", e.aimd.rate)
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
		{"two_seconds", 100 * time.Millisecond, 2 * time.Second, 48_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const initial = 288_000
			now := time.Unix(100, 0)
			a := testAIMD(t, initial, nil)
			a.state, a.lastChange, a.rtt = "increase", now.Add(-tc.elapsed), tc.rtt
			a.capacity = linkCapacity{estimate: initial / 1000, deviation: .4, valid: true}
			a.update("normal", initial, true, now, false, false)
			if want := initial + tc.increase; math.Abs(a.rate-want) > 1e-6 {
				t.Fatalf("rate=%f, want=%f", a.rate, want)
			}
		})
	}
}

func TestNearCapacityRatioZeroIsAdditiveWheneverCapacityIsKnown(t *testing.T) {
	now := time.Unix(100, 0)
	for _, ratio := range []float64{.8, 0} {
		a := testAIMD(t, 500_000, func(c *tuning.AIMD) { c.NearCapacityRatio = ratio })
		a.state, a.lastChange, a.rtt = "increase", now.Add(-time.Second), 100*time.Millisecond
		a.capacity = linkCapacity{estimate: 1_000, deviation: .4, valid: true}
		a.update("normal", 1_000_000, true, now, false, false)
		multiplicative := math.Abs(a.rate-540_000) < 1e-6
		if multiplicative != (ratio != 0) {
			t.Errorf("ratio %v: rate %f", ratio, a.rate)
		}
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
		now := time.Unix(100, 0)
		a := testAIMD(t, capacity, nil)
		a.state, a.lastChange, a.rtt = "increase", now.Add(-time.Second), time.Second
		a.capacity = linkCapacity{estimate: capacity / 1000, deviation: .4, valid: true}
		a.update("normal", tc.throughput, true, now, false, false)
		if math.Abs(a.rate-tc.want) > 1e-3 {
			t.Fatalf("throughput=%f rate=%f want=%f", tc.throughput, a.rate, tc.want)
		}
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

func TestEstimatorREMBCapsOnlyTheOutput(t *testing.T) {
	e, _ := NewBandwidthEstimator(3_500_000, 5_260_000)
	e.transportFed, e.delayLimit, e.lossTarget = true, 3_000_000, 3_000_000
	if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 2_000_000}}, nil); err != nil {
		t.Fatal(err)
	}
	if e.GetTargetBitrate() != 2_000_000 || e.lossTarget != 3_000_000 {
		t.Fatalf("REMB 2 Mbps: target %d, estimate %f", e.GetTargetBitrate(), e.lossTarget)
	}
	if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 4_000_000}}, nil); err != nil {
		t.Fatal(err)
	}
	if e.GetTargetBitrate() != 3_000_000 || e.maximum != 5_260_000 {
		t.Fatalf("raising the REMB did not return to the estimate at once: %d", e.GetTargetBitrate())
	}
	if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: float32(math.NaN())}}, nil); err != nil {
		t.Fatal(err)
	}
	if e.receiverLimit != 4_000_000 {
		t.Fatal("invalid REMB replaced valid cap")
	}
	if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 1_000}}, nil); err != nil {
		t.Fatal(err)
	}
	if e.GetTargetBitrate() != congestionControllerMinBitrate {
		t.Fatalf("REMB below the minimum: %d", e.GetTargetBitrate())
	}
	if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 0}}, nil); err != nil {
		t.Fatal(err)
	}
	if !math.IsInf(e.receiverLimit, 1) || e.GetTargetBitrate() != 3_000_000 {
		t.Fatalf("REMB 0 did not lift the cap: %d", e.GetTargetBitrate())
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

func lossReports(e *BandwidthEstimator, now time.Time, highest uint32, lost uint32) error {
	return e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{{SSRC: 1, LastSequenceNumber: highest, TotalLost: lost}}}}, nil)
}

func TestHeavyLossCutsOncePerFractionAndInterval(t *testing.T) {
	e, _ := NewBandwidthEstimator(2_000_000, 5_000_000)
	e.AddStream(&interceptor.StreamInfo{SSRC: 1}, nil)
	now := e.epoch
	e.now = func() time.Time { return now }
	e.transportFed = true
	if err := lossReports(e, now, 100, 0); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Second)
	if err := lossReports(e, now, 110, 3); err != nil {
		t.Fatal(err)
	}
	if e.lossFraction != 0 || e.lossTarget != 2_000_000 {
		t.Fatal("fewer than 20 packets produced a loss fraction")
	}
	if err := lossReports(e, now, 200, 30); err != nil {
		t.Fatal(err)
	}
	if e.lossFraction != 76 || math.Abs(e.lossTarget-2_000_000*(512-76)/512.) > 1e-6 {
		t.Fatalf("30%% loss over 100 packets: fraction=%d target=%f", e.lossFraction, e.lossTarget)
	}
	cut := e.lossTarget
	now = now.Add(time.Second)
	if err := e.WriteRTCP(nil, nil); err != nil {
		t.Fatal(err)
	}
	if e.lossTarget != cut {
		t.Fatal("cut twice on one loss fraction")
	}
	now = now.Add(100 * time.Millisecond)
	e.lastLossDecrease = now.Add(-299 * time.Millisecond)
	if err := lossReports(e, now, 300, 60); err != nil {
		t.Fatal(err)
	}
	if e.lossTarget != cut {
		t.Fatal("cut within 300 ms + RTT of the last cut")
	}
	now = now.Add(time.Millisecond)
	if err := e.WriteRTCP(nil, nil); err != nil {
		t.Fatal(err)
	}
	if e.lossTarget != math.Floor(cut*(512-76)/512) {
		t.Fatalf("deferred cut not applied once the interval passed: %f", e.lossTarget)
	}
}

func TestHeavyLossClassicCutIgnoresAcknowledgedRate(t *testing.T) {
	for _, transportFed := range []bool{true, false} {
		e, _ := NewBandwidthEstimator(2_000_000, 5_000_000)
		e.AddStream(&interceptor.StreamInfo{SSRC: 1}, nil)
		now := e.epoch
		e.now = func() time.Time { return now }
		e.transportFed, e.acked, e.hasAcked = transportFed, 1_900_000, true
		if err := lossReports(e, now, 100, 0); err != nil {
			t.Fatal(err)
		}
		now = now.Add(3 * time.Second)
		if err := lossReports(e, now, 200, 30); err != nil {
			t.Fatal(err)
		}
		if want := math.Floor(2_000_000 * (512 - 76) / 512.); e.lossTarget != want {
			t.Fatalf("transport feedback %v: cut to %f, want %f", transportFed, e.lossTarget, want)
		}
	}
}

func TestModerateLossHoldsTheClassicBranch(t *testing.T) {
	for _, transportFed := range []bool{true, false} {
		e, _ := NewBandwidthEstimator(1_000_000, 5_000_000)
		e.AddStream(&interceptor.StreamInfo{SSRC: 1}, nil)
		now := e.epoch
		e.now = func() time.Time { return now }
		e.transportFed = transportFed
		if err := lossReports(e, now, 100, 0); err != nil {
			t.Fatal(err)
		}
		now = now.Add(3 * time.Second)
		if err := lossReports(e, now, 200, 5); err != nil {
			t.Fatal(err)
		}
		if e.lossFraction != 12 {
			t.Fatalf("5%% loss: fraction %d", e.lossFraction)
		}
		now = now.Add(time.Second)
		if err := e.WriteRTCP(nil, nil); err != nil {
			t.Fatal(err)
		}
		if e.lossTarget != 1_000_000 {
			t.Fatalf("transport feedback %v: 5%% loss gave %f", transportFed, e.lossTarget)
		}
		if err := lossReports(e, now, 300, 6); err != nil {
			t.Fatal(err)
		}
		if e.lossFraction != 2 || e.lossTarget != 1_081_000 {
			t.Fatalf("1%% loss: fraction %d, increase to %f, want 1.08 x the last second's minimum + 1 kbps", e.lossFraction, e.lossTarget)
		}
		now = now.Add(time.Second)
		if err := e.WriteRTCP(nil, nil); err != nil {
			t.Fatal(err)
		}
		if e.lossTarget != 1_168_480 {
			t.Fatalf("1%% loss a second later: %f", e.lossTarget)
		}
	}
}

func TestRobustThroughputUsesLowerOfSendAndReceiveRates(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	var results []packetResult
	for i := range int64(20) {
		results = append(results, packetResult{seq: i, sent: i * 10_000, recv: 50_000 + i*5_000, size: 1_000})
	}
	e.throughput.add(results[:9])
	if _, ok := e.throughput.bitrate(); ok {
		t.Fatal("estimate from fewer than 10 packets")
	}
	e.throughput.add(results[9:])
	if rate, ok := e.throughput.bitrate(); !ok || rate != 800_000 {
		t.Fatalf("rate %f: want the send rate, the lower one", rate)
	}
}

func TestRobustThroughputReplacesLargestReceiveGap(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	var results []packetResult
	for i := range int64(20) {
		results = append(results, packetResult{seq: i, sent: i * 2_000, recv: 50_000 + i*5_000, size: 1_000})
	}
	results = append(results, packetResult{seq: 20, sent: 40_000, recv: 600_000, size: 1_000})
	e.throughput.add(results)
	if rate, ok := e.throughput.bitrate(); !ok || rate != 1_600_000 {
		t.Fatalf("rate %f: want 20 kB over 550 ms less the 455 ms gap plus the 5 ms one", rate)
	}
}

func TestRobustThroughputWindowAndReordering(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	var results []packetResult
	for i := range int64(40) {
		results = append(results, packetResult{seq: i, sent: i * 50_000, recv: i * 50_000, size: 1_000})
	}
	e.throughput.add(results)
	w := e.throughput.window[e.throughput.head:]
	if len(w) != 21 || w[len(w)-1].recv-w[0].recv != time.Second.Microseconds() {
		t.Fatalf("window should keep the smallest set above 20 packets and 1 s: %d packets", len(w))
	}
	e.throughput.add([]packetResult{{seq: 40, sent: 1_960_000, recv: 1_940_000, size: 1_000}})
	w = e.throughput.window[e.throughput.head:]
	if w[len(w)-1].seq != 39 || w[len(w)-2].seq != 40 {
		t.Fatal("reordered feedback not sorted by receive time")
	}
	e.throughput.add([]packetResult{{seq: 41, sent: 2_000_000, recv: 900_000, size: 1_000}})
	if len(e.throughput.window[e.throughput.head:]) != 0 || e.throughput.hasDiscarded {
		t.Fatal("reordering of more than 1 s did not clear the window")
	}
}

func TestStreamTimeoutRestartsTheDelayDetector(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 5_000_000)
	now := e.epoch
	e.now = func() time.Time { return now }
	w := e.AddStream(&interceptor.StreamInfo{RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{ID: 3, URI: sdp.TransportCCURI}}}, interceptor.RTPWriterFunc(func(_ *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) { return len(p), nil }))
	feed := func(count int) {
		base := uint16(e.nextTransport)
		deltas := []int64{0}
		for range count {
			if _, err := w.Write(&rtp.Header{Version: 2, SequenceNumber: uint16(e.nextTransport)}, make([]byte, 100), nil); err != nil {
				t.Fatal(err)
			}
			deltas = append(deltas, 10_000)
			now = now.Add(10 * time.Millisecond)
		}
		deltas = deltas[:count]
		fb := received(base, deltas...)
		fb.ReferenceTime = uint32(now.Sub(e.epoch) / (64 * time.Millisecond))
		if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
			t.Fatal(err)
		}
	}
	feed(10)
	if e.deltas != 8 {
		t.Fatalf("10 groups gave %d deltas", e.deltas)
	}
	now = now.Add(1900 * time.Millisecond)
	feed(10)
	if e.deltas <= 8 {
		t.Fatalf("detector restarted after exactly 2 s: %d deltas", e.deltas)
	}
	now = now.Add(1900*time.Millisecond + time.Millisecond)
	feed(10)
	if e.deltas != 8 {
		t.Fatalf("detector kept its state across more than 2 s without feedback: %d deltas", e.deltas)
	}
}

func TestEncoderMinimumFromScalabilityStructure(t *testing.T) {
	if got := vp9MinBitrate(480, 270); got != 121_000 {
		t.Fatalf("480x270: %f", got)
	}
	if got := vp9MinBitrate(320, 180); got != 49_000 {
		t.Fatalf("320x180: %f", got)
	}
	if got := vp9MinBitrate(160, 90); got != 30_000 {
		t.Fatalf("160x90: %f", got)
	}
	e, _ := NewBandwidthEstimator(1_000_000, 5_000_000)
	if e.minimum != congestionControllerMinBitrate {
		t.Fatalf("minimum before any media: %f", e.minimum)
	}
	w := e.AddStream(&interceptor.StreamInfo{SSRC: 1, MimeType: "video/VP9"}, interceptor.RTPWriterFunc(func(_ *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) { return len(p), nil }))
	ss := []byte{0x0a, 0x30, 0x01, 0xe0, 0x01, 0x0e, 0x03, 0xc0, 0x02, 0x1c}
	if _, err := w.Write(&rtp.Header{Version: 2, SSRC: 1}, ss, nil); err != nil {
		t.Fatal(err)
	}
	if e.minimum != 121_000 || e.aimd.minimum != 121_000 {
		t.Fatalf("minimum from a 480x270 base layer: %f", e.minimum)
	}
	if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 50_000}}, nil); err != nil {
		t.Fatal(err)
	}
	if e.GetTargetBitrate() != 121_000 {
		t.Fatalf("target below the encoder minimum: %d", e.GetTargetBitrate())
	}
}
