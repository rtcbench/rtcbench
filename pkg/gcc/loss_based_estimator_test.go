package gcc

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

type lossLoop struct {
	t       *testing.T
	e       *BandwidthEstimator
	now     time.Time
	w       interceptor.RTPWriter
	pending []uint16
	sent    []time.Duration
	budget  float64
	rtpSeq  uint16
	lost    uint32
	ms      int
}

func newLossLoop(t *testing.T, cfg *tuning.WebRTC, start, maximum int) *lossLoop {
	e, err := NewTunedBandwidthEstimator(cfg, start, maximum)
	if err != nil {
		t.Fatal(err)
	}
	l := &lossLoop{t: t, e: e, now: e.epoch}
	e.now = func() time.Time { return l.now }
	l.w = e.AddStream(&interceptor.StreamInfo{SSRC: 1, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{ID: 3, URI: sdp.TransportCCURI}}},
		interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			return h.MarshalSize() + len(p), nil
		}))
	return l
}

func (l *lossLoop) run(d time.Duration, content int, lossPercent int, reportLossPercent int) {
	for end := l.ms + int(d.Milliseconds()); l.ms < end; {
		l.ms++
		l.now = l.now.Add(time.Millisecond)
		l.budget += float64(min(l.e.GetTargetBitrate(), content)) / 8 / 1000
		for l.budget >= 1200 {
			l.budget -= 1200
			l.pending = append(l.pending, uint16(l.e.nextTransport))
			l.sent = append(l.sent, l.now.Sub(l.e.epoch))
			if _, err := l.w.Write(&rtp.Header{Version: 2, SSRC: 1, SequenceNumber: l.rtpSeq}, make([]byte, 1200-20), nil); err != nil {
				l.t.Fatal(err)
			}
			l.rtpSeq++
		}
		if l.ms%100 != 0 || len(l.pending) == 0 {
			continue
		}
		fb := &rtcp.TransportLayerCC{BaseSequenceNumber: l.pending[0], PacketStatusCount: uint16(len(l.pending))}
		var arrivals []int64
		for i, seq := range l.pending {
			status := uint16(rtcp.TypeTCCPacketReceivedSmallDelta)
			if int(seq)*37%100 < lossPercent {
				status = rtcp.TypeTCCPacketNotReceived
			} else {
				arrivals = append(arrivals, (l.sent[i]+20*time.Millisecond).Microseconds()+1_000_000)
			}
			fb.PacketChunks = append(fb.PacketChunks, &rtcp.RunLengthChunk{PacketStatusSymbol: status, RunLength: 1})
		}
		if len(arrivals) > 0 {
			ref := arrivals[0] / 64000
			fb.ReferenceTime = uint32(ref)
			prev := ref * 64000
			for _, a := range arrivals {
				fb.RecvDeltas = append(fb.RecvDeltas, &rtcp.RecvDelta{Type: rtcp.TypeTCCPacketReceivedSmallDelta, Delta: a - prev})
				prev = a
			}
		}
		packets := []rtcp.Packet{fb}
		l.lost += uint32(len(l.pending) * reportLossPercent / 100)
		if l.ms%1000 == 0 {
			packets = append(packets, &rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{{SSRC: 1, LastSequenceNumber: uint32(l.rtpSeq - 1), TotalLost: l.lost}}})
		}
		l.pending, l.sent = l.pending[:0], l.sent[:0]
		if err := l.e.WriteRTCP(packets, nil); err != nil {
			l.t.Fatal(err)
		}
	}
}

func TestLossBasedEstimatorIsReadyAfterThreeObservations(t *testing.T) {
	l := newLossLoop(t, nil, 2_000_000, 5_000_000)
	l.run(700*time.Millisecond, 2_000_000, 0, 0)
	if l.e.lossBased.numObservations != 2 || l.e.lossBased.ready() {
		t.Fatalf("%d observations after 700 ms, ready %v", l.e.lossBased.numObservations, l.e.lossBased.ready())
	}
	l.run(300*time.Millisecond, 2_000_000, 0, 0)
	if l.e.lossBased.numObservations != 3 || !l.e.lossBased.ready() {
		t.Fatalf("%d observations after 1 s, ready %v", l.e.lossBased.numObservations, l.e.lossBased.ready())
	}
	if l.e.lossBasedState != lossBasedDelayBasedEstimate || l.e.lossTarget > l.e.delayLimit {
		t.Fatalf("state %v, estimate %f above the delay-based %f", l.e.lossBasedState, l.e.lossTarget, l.e.delayLimit)
	}
}

func TestLossBasedEstimatorFollowsTransportFeedbackLossNotReceiverReports(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		cfg := tuning.Default()
		cfg.BandwidthEstimation.LossBased.Enabled = enabled
		l := newLossLoop(t, &cfg, 2_500_000, 3_760_000)
		l.run(10*time.Second, 2_500_000, 20, 0)
		target := l.e.GetTargetBitrate()
		if enabled && (target > 1_000_000 || l.e.lossBasedState == lossBasedDelayBasedEstimate) {
			t.Fatalf("20%% transport-feedback loss: target %d, state %v", target, l.e.lossBasedState)
		}
		if !enabled && (target < 3_000_000 || l.e.lossBased.ready()) {
			t.Fatalf("disabled: 20%% transport-feedback loss without receiver-report loss gave %d", target)
		}
	}
}

func TestLossBasedEstimatorReplacesClassicBranchOnceReady(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		cfg := tuning.Default()
		cfg.BandwidthEstimation.LossBased.Enabled = enabled
		l := newLossLoop(t, &cfg, 2_000_000, 5_000_000)
		l.run(3*time.Second, 2_000_000, 0, 0)
		l.run(900*time.Millisecond, 2_000_000, 0, 30)
		before := l.e.lossTarget
		l.run(100*time.Millisecond, 2_000_000, 0, 30)
		if l.e.lossFraction < 64 {
			t.Fatalf("receiver-report loss fraction %d", l.e.lossFraction)
		}
		if enabled && l.e.lossTarget < before {
			t.Fatalf("classic cut applied once LossBasedBweV2 was ready: %f -> %f", before, l.e.lossTarget)
		}
		if !enabled && l.e.lossTarget > math.Floor(before*(512-float64(l.e.lossFraction))/512) {
			t.Fatalf("classic cut missing without LossBasedBweV2: %f -> %f", before, l.e.lossTarget)
		}
	}
}

func TestLossBasedEstimatorEndsStartPhaseWhenReady(t *testing.T) {
	l := newLossLoop(t, nil, 1_000_000, 8_000_000)
	if err := l.e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 6_000_000}}, nil); err != nil {
		t.Fatal(err)
	}
	if l.e.lossTarget != 6_000_000 {
		t.Fatalf("start phase did not trust the REMB: %f", l.e.lossTarget)
	}
	l = newLossLoop(t, nil, 1_000_000, 8_000_000)
	l.run(time.Second, 1_000_000, 0, 0)
	if !l.e.lossBased.readyToUseInStartPhase() {
		t.Fatal("not ready to use in the start phase")
	}
	if err := l.e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverEstimatedMaximumBitrate{Bitrate: 6_000_000}}, nil); err != nil {
		t.Fatal(err)
	}
	if l.e.lossTarget >= 6_000_000 || l.e.lossTarget > l.e.delayLimit {
		t.Fatalf("start phase raised the estimate after LossBasedBweV2 was ready: %f", l.e.lossTarget)
	}
}

func TestLossOnlyFeedbackReachesLossBased(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	start := e.epoch
	e.remember(0, start, 1200)
	e.remember(1, start.Add(300*time.Millisecond), 1200)
	e.lossBased.setBandwidthEstimate(1_000_000)
	fb := &rtcp.TransportLayerCC{BaseSequenceNumber: 0, PacketStatusCount: 2, PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{RunLength: 2}}}
	if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
		t.Fatal(err)
	}
	o := e.lossBased.observations[0]
	if e.lossBased.numObservations != 1 || o.numLostPackets != 2 || o.lostSize != 2400 || e.transportFed {
		t.Fatalf("lost-only feedback: %d observations, %+v", e.lossBased.numObservations, o)
	}
}

func TestPadToTargetFollowsIncreaseUsingPadding(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	var p Padding
	if p.PadToTarget() || e.PadToTarget() {
		t.Fatal("padding to the target before any loss-based state")
	}
	p.set(e)
	for state, want := range map[lossBasedState]bool{lossBasedIncreasing: false, lossBasedIncreaseUsingPadding: true, lossBasedDecreasing: false, lossBasedDelayBasedEstimate: false} {
		e.lossBasedState = state
		if p.PadToTarget() != want || e.GetStats()["lossBasedState"] != state.String() {
			t.Fatalf("state %v: pad to target %v", state, p.PadToTarget())
		}
	}
}

func TestLossBasedTuningIsCreateConfig(t *testing.T) {
	d := tuning.Default().BandwidthEstimation.LossBased
	got := lossBasedConfigFrom(d)
	want := defaultLossBasedConfig()
	if got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("tuning defaults:\n%+v\nCreateConfig defaults:\n%+v", got, want)
	}
	d.Enabled = false
	if lossBasedConfigFrom(d) != nil || newLossBasedBweV2(lossBasedConfigFrom(d)).enabled() {
		t.Fatal("disabled tuning gave an estimator")
	}
	d = tuning.Default().BandwidthEstimation.LossBased
	d.InstantUpperBoundBwBalanceKbps, d.ObservationWindowSize, d.PaddingDuration, d.UseInStartPhase = 250, 5, 0, false
	c := lossBasedConfigFrom(d)
	if c.instantUpperBoundBandwidthBalance != 250_000 || c.observationWindowSize != 5 || c.paddingDuration != 0 || c.useInStartPhase {
		t.Fatalf("tuning not applied: %+v", c)
	}
	d.BwRampupUpperBoundFactor = 1
	if newLossBasedBweV2(lossBasedConfigFrom(d)).enabled() {
		t.Fatal("invalid configuration enabled")
	}
}

func TestLossBasedInstantUpperBoundAndSpikeFilter(t *testing.T) {
	c := defaultLossBasedConfig()
	c.observationWindowSize = 5
	c.minNumObservations = 1
	var f lbFeedback
	l := newLossBasedBweV2(&c)
	l.setBandwidthEstimate(1_000_000)
	for i := range int64(4) {
		l.updateBandwidthEstimate(f.received(i*lbObservationDurationLowerBound), plusInfinity, false)
	}
	l.updateBandwidthEstimate(f.fullLoss(4*lbObservationDurationLowerBound, 2), plusInfinity, false)
	if l.averageReportedLossRatio != 0 || l.instantUpperBound() != plusInfinity {
		t.Fatalf("one lossy observation at the median sending rate was not dropped: loss %f", l.averageReportedLossRatio)
	}
	l.updateBandwidthEstimate(f.fullLoss(5*lbObservationDurationLowerBound, 5), plusInfinity, false)
	if l.averageReportedLossRatio < 0.3 {
		t.Fatalf("lossy burst at over twice the median sending rate was dropped: loss %f", l.averageReportedLossRatio)
	}
	l.averageReportedLossRatio = 0.15
	l.calculateInstantUpperBound()
	if l.instantUpperBound() != 1_000_000 {
		t.Fatalf("15%% loss caps at %d, want 100 kbps / 0.1", l.instantUpperBound())
	}
}

func TestLossBasedHoldsAfterADropAndDoublesTheHold(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "")
	l.setBandwidthEstimate(2_500_000)
	l.updateBandwidthEstimate(f.fiftyPercentLoss(0), plusInfinity, false)
	held := lbEstimate(l)
	if lbState(l) != lossBasedDecreasing || l.lastHoldInfo.timestamp != lbObservationDurationLowerBound+300_000 || l.lastHoldInfo.duration != 600_000 || l.lastHoldInfo.rate != held {
		t.Fatalf("hold after the drop: %+v, estimate %d", l.lastHoldInfo, held)
	}
	l.setAcknowledgedBitrate(held / 2)
	l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound), plusInfinity, false)
	if lbEstimate(l) != held || lbState(l) != lossBasedDecreasing {
		t.Fatalf("estimate %d state %v rose during the hold", lbEstimate(l), lbState(l))
	}
	l.updateBandwidthEstimate(f.received(2*lbObservationDurationLowerBound), plusInfinity, false)
	if lbEstimate(l) <= held || lbState(l) != lossBasedIncreaseUsingPadding {
		t.Fatalf("estimate %d state %v after the hold", lbEstimate(l), lbState(l))
	}
	l.updateBandwidthEstimate(f.fullLoss(3*lbObservationDurationLowerBound, 2), plusInfinity, false)
	if lbState(l) != lossBasedDecreasing || l.lastHoldInfo.duration != 1_200_000 {
		t.Fatalf("second drop: state %v hold %+v", lbState(l), l.lastHoldInfo)
	}
}
