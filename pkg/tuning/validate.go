package tuning

import (
	"errors"
	"fmt"
	"time"
)

type checker struct {
	prefix string
	errs   []error
}

func (c *checker) fail(name, rule string, value any) {
	c.errs = append(c.errs, fmt.Errorf("%s.%s must be %s, got %v", c.prefix, name, rule, value))
}

func (c *checker) positive(name string, v float64) {
	if !(v > 0) {
		c.fail(name, "greater than 0", v)
	}
}

func (c *checker) atLeast(name string, v, lo float64) {
	if !(v >= lo) {
		c.fail(name, fmt.Sprintf("at least %v", lo), v)
	}
}

func (c *checker) between(name string, v, lo, hi float64) {
	if !(v >= lo && v <= hi) {
		c.fail(name, fmt.Sprintf("between %v and %v", lo, hi), v)
	}
}

func (c *checker) belowOne(name string, v float64) {
	if !(v >= 0 && v < 1) {
		c.fail(name, "at least 0 and less than 1", v)
	}
}

func (c *checker) aboveOne(name string, v float64) {
	if !(v > 1) {
		c.fail(name, "greater than 1", v)
	}
}

func (c *checker) duration(name string, d time.Duration, allowZero bool) {
	if d < 0 || d == 0 && !allowZero {
		rule := "a positive duration"
		if allowZero {
			rule = "a duration of 0 or more"
		}
		c.fail(name, rule, d)
	}
}

func (t WebRTC) Validate() error {
	c := &checker{prefix: "spec.webrtc"}

	b := t.BandwidthEstimation
	c.atLeast("bandwidthEstimation.startBitrateKbps", float64(b.StartBitrateKbps), 0)
	c.atLeast("bandwidthEstimation.minBitrateKbps", float64(b.MinBitrateKbps), 0)
	if b.MaxBitrateKbps != 0 {
		c.atLeast("bandwidthEstimation.maxBitrateKbps", float64(b.MaxBitrateKbps), float64(max(b.MinBitrateKbps, 5)))
	}
	c.duration("bandwidthEstimation.initialRTT", b.InitialRTT, false)
	c.duration("bandwidthEstimation.feedbackHistory", b.FeedbackHistory, false)

	tp := b.Throughput
	c.atLeast("bandwidthEstimation.throughput.windowPackets", float64(tp.WindowPackets), 2)
	c.atLeast("bandwidthEstimation.throughput.maxWindowPackets", float64(tp.MaxWindowPackets), float64(tp.WindowPackets))
	c.between("bandwidthEstimation.throughput.requiredPackets", float64(tp.RequiredPackets), 2, float64(tp.WindowPackets))
	c.duration("bandwidthEstimation.throughput.minWindowDuration", tp.MinWindowDuration, false)
	if tp.MaxWindowDuration < tp.MinWindowDuration {
		c.fail("bandwidthEstimation.throughput.maxWindowDuration", "at least minWindowDuration", tp.MaxWindowDuration)
	}

	ia := b.InterArrival
	c.duration("bandwidthEstimation.interArrival.sendTimeGroupLength", ia.SendTimeGroupLength, false)
	c.duration("bandwidthEstimation.interArrival.burstDeltaThreshold", ia.BurstDeltaThreshold, true)
	c.duration("bandwidthEstimation.interArrival.maxBurstDuration", ia.MaxBurstDuration, true)
	c.duration("bandwidthEstimation.interArrival.arrivalTimeOffsetThreshold", ia.ArrivalTimeOffsetThreshold, false)
	c.atLeast("bandwidthEstimation.interArrival.reorderedResetThreshold", float64(ia.ReorderedResetThreshold), 1)
	c.duration("bandwidthEstimation.interArrival.streamTimeout", ia.StreamTimeout, false)

	tl := b.Trendline
	c.atLeast("bandwidthEstimation.trendline.windowSize", float64(tl.WindowSize), 2)
	if !(tl.SmoothingCoefficient >= 0 && tl.SmoothingCoefficient < 1) {
		c.fail("bandwidthEstimation.trendline.smoothingCoefficient", "at least 0 and less than 1", tl.SmoothingCoefficient)
	}
	c.positive("bandwidthEstimation.trendline.thresholdGain", tl.ThresholdGain)
	c.atLeast("bandwidthEstimation.trendline.minNumDeltas", float64(tl.MinNumDeltas), 1)
	c.duration("bandwidthEstimation.trendline.overusingTimeThreshold", tl.OverusingTimeThreshold, true)
	c.atLeast("bandwidthEstimation.trendline.thresholdUpGain", tl.ThresholdUpGain, 0)
	c.atLeast("bandwidthEstimation.trendline.thresholdDownGain", tl.ThresholdDownGain, 0)
	c.atLeast("bandwidthEstimation.trendline.maxAdaptOffsetMs", tl.MaxAdaptOffsetMs, 0)
	c.positive("bandwidthEstimation.trendline.minThresholdMs", tl.MinThresholdMs)
	c.atLeast("bandwidthEstimation.trendline.maxThresholdMs", tl.MaxThresholdMs, tl.MinThresholdMs)
	c.between("bandwidthEstimation.trendline.initialThresholdMs", tl.InitialThresholdMs, tl.MinThresholdMs, tl.MaxThresholdMs)

	a := b.AIMD
	c.atLeast("bandwidthEstimation.aimd.increasePerSecond", a.IncreasePerSecond, 1)
	c.atLeast("bandwidthEstimation.aimd.minIncreaseKbps", a.MinIncreaseKbps, 0)
	c.between("bandwidthEstimation.aimd.nearCapacityRatio", a.NearCapacityRatio, 0, 1)
	c.positive("bandwidthEstimation.aimd.nearCapacityPacketBytes", float64(a.NearCapacityPacketBytes))
	c.positive("bandwidthEstimation.aimd.nearCapacityFrameRate", a.NearCapacityFrameRate)
	c.duration("bandwidthEstimation.aimd.responseTimeOffset", a.ResponseTimeOffset, true)
	c.atLeast("bandwidthEstimation.aimd.minNearCapacityIncreaseKbps", a.MinNearCapacityIncreaseKbps, 0)
	c.positive("bandwidthEstimation.aimd.throughputLimitFactor", a.ThroughputLimitFactor)
	c.atLeast("bandwidthEstimation.aimd.throughputLimitOffsetKbps", a.ThroughputLimitOffsetKbps, 0)
	if !(a.Beta > 0 && a.Beta <= 1) {
		c.fail("bandwidthEstimation.aimd.beta", "greater than 0 and at most 1", a.Beta)
	}
	c.atLeast("bandwidthEstimation.aimd.decreaseOffsetKbps", a.DecreaseOffsetKbps, 0)
	c.duration("bandwidthEstimation.aimd.minReductionInterval", a.MinReductionInterval, true)
	if a.MaxReductionInterval < a.MinReductionInterval {
		c.fail("bandwidthEstimation.aimd.maxReductionInterval", "at least minReductionInterval", a.MaxReductionInterval)
	}
	c.atLeast("bandwidthEstimation.aimd.capacityDeviations", a.CapacityDeviations, 0)
	c.atLeast("bandwidthEstimation.aimd.capacityMinDeviation", a.CapacityMinDeviation, 0)
	c.atLeast("bandwidthEstimation.aimd.capacityMaxDeviation", a.CapacityMaxDeviation, a.CapacityMinDeviation)
	c.between("bandwidthEstimation.aimd.capacitySampleWeight", a.CapacitySampleWeight, 0, 1)
	c.duration("bandwidthEstimation.aimd.staleCapacityAfter", a.StaleCapacityAfter, true)
	c.between("bandwidthEstimation.aimd.applicationLimitedRatio", a.ApplicationLimitedRatio, 0, 1)
	c.duration("bandwidthEstimation.aimd.applicationLimitedWindow", a.ApplicationLimitedWindow, false)

	l := b.Loss
	c.atLeast("bandwidthEstimation.loss.minPackets", float64(l.MinPackets), 1)
	c.between("bandwidthEstimation.loss.increaseThresholdPercent", l.IncreaseThresholdPercent, 0, l.DecreaseThresholdPercent)
	c.between("bandwidthEstimation.loss.decreaseThresholdPercent", l.DecreaseThresholdPercent, 0, 100)
	c.between("bandwidthEstimation.loss.decreaseFactor", l.DecreaseFactor, 0, 1)
	c.duration("bandwidthEstimation.loss.decreaseInterval", l.DecreaseInterval, true)

	lb := b.LossBased
	c.positive("bandwidthEstimation.lossBased.instantUpperBoundBwBalanceKbps", lb.InstantUpperBoundBwBalanceKbps)
	c.belowOne("bandwidthEstimation.lossBased.instantUpperBoundLossOffset", lb.InstantUpperBoundLossOffset)
	c.positive("bandwidthEstimation.lossBased.inherentLossUpperBoundBwBalanceKbps", lb.InherentLossUpperBoundBwBalanceKbps)
	c.belowOne("bandwidthEstimation.lossBased.lossThresholdOfHighBandwidthPreference", lb.LossThresholdOfHighBandwidthPreference)
	c.duration("bandwidthEstimation.lossBased.observationDurationLowerBound", lb.ObservationDurationLowerBound, false)
	c.atLeast("bandwidthEstimation.lossBased.observationWindowSize", float64(lb.ObservationWindowSize), 2)
	c.atLeast("bandwidthEstimation.lossBased.minNumObservations", float64(lb.MinNumObservations), 1)
	c.aboveOne("bandwidthEstimation.lossBased.bwRampupUpperBoundFactor", lb.BwRampupUpperBoundFactor)
	c.aboveOne("bandwidthEstimation.lossBased.bwRampupUpperBoundInHoldFactor", lb.BwRampupUpperBoundInHoldFactor)
	c.atLeast("bandwidthEstimation.lossBased.bwRampupUpperBoundHoldThreshold", lb.BwRampupUpperBoundHoldThreshold, 0)
	c.atLeast("bandwidthEstimation.lossBased.lowerBoundByAckedRateFactor", lb.LowerBoundByAckedRateFactor, 0)
	c.atLeast("bandwidthEstimation.lossBased.holdDurationFactor", lb.HoldDurationFactor, 0)
	c.duration("bandwidthEstimation.lossBased.paddingDuration", lb.PaddingDuration, true)

	pr := b.Probing
	c.positive("bandwidthEstimation.probing.firstExponentialProbeScale", pr.FirstExponentialProbeScale)
	c.atLeast("bandwidthEstimation.probing.secondExponentialProbeScale", pr.SecondExponentialProbeScale, 0)
	c.positive("bandwidthEstimation.probing.furtherExponentialProbeScale", pr.FurtherExponentialProbeScale)
	c.between("bandwidthEstimation.probing.furtherProbeThreshold", pr.FurtherProbeThreshold, 0, 1)
	c.duration("bandwidthEstimation.probing.alrProbingInterval", pr.ALRProbingInterval, false)
	c.positive("bandwidthEstimation.probing.alrProbeScale", pr.ALRProbeScale)
	c.atLeast("bandwidthEstimation.probing.firstAllocationProbeScale", pr.FirstAllocationProbeScale, 0)
	c.atLeast("bandwidthEstimation.probing.secondAllocationProbeScale", pr.SecondAllocationProbeScale, 0)
	c.positive("bandwidthEstimation.probing.allocationProbeLimitByCurrentScale", pr.AllocationProbeLimitByCurrentScale)
	c.atLeast("bandwidthEstimation.probing.minProbePacketsSent", float64(pr.MinProbePacketsSent), 1)
	c.duration("bandwidthEstimation.probing.minProbeDuration", pr.MinProbeDuration, false)
	c.duration("bandwidthEstimation.probing.minProbeDelta", pr.MinProbeDelta, false)
	c.positive("bandwidthEstimation.probing.lossLimitedProbeScale", pr.LossLimitedProbeScale)
	c.atLeast("bandwidthEstimation.probing.skipIfEstimateLargerThanFractionOfMax", pr.SkipIfEstimateLargerThanFractionOfMax, 0)
	c.positive("bandwidthEstimation.probing.skipProbeMaxAllocatedScale", pr.SkipProbeMaxAllocatedScale)
	c.atLeast("bandwidthEstimation.probing.maxProbingBitrateKbps", float64(pr.MaxProbingBitrateKbps), 1)
	c.duration("bandwidthEstimation.probing.maxProbeDelay", pr.MaxProbeDelay, true)
	c.atLeast("bandwidthEstimation.probing.minPacketSizeBytes", float64(pr.MinPacketSizeBytes), 0)

	p := t.Pacing
	c.positive("pacing.factor", p.Factor)
	c.duration("pacing.burstInterval", p.BurstInterval, true)
	c.atLeast("pacing.maxBurstBytes", float64(p.MaxBurstBytes), 0)
	c.duration("pacing.maxDebt", p.MaxDebt, false)
	c.duration("pacing.maxQueueTime", p.MaxQueueTime, false)
	c.duration("pacing.paddingDuration", p.PaddingDuration, false)

	r := t.Retransmission
	c.between("retransmission.maxNacksPerPacket", float64(r.MaxNacksPerPacket), 0, 65535)
	c.duration("retransmission.resendRTTMargin", r.ResendRTTMargin, true)

	pd := t.Padding
	c.atLeast("padding.padUpToFactor", pd.PadUpToFactor, 1)
	c.atLeast("padding.minPayloadPaddingBytes", float64(pd.MinPayloadPaddingBytes), 0)
	c.atLeast("padding.maxPaddingSizeFactor", pd.MaxPaddingSizeFactor, 1)
	c.between("padding.paddingPacketBytes", float64(pd.PaddingPacketBytes), 1, 255)

	c.duration("keyframes.minInterval", t.Keyframes.MinInterval, true)

	ly := t.Layers
	c.atLeast("layers.hysteresis", ly.Hysteresis, 1)
	if !(ly.SpatialRateScaling > 0 && ly.SpatialRateScaling <= 1) {
		c.fail("layers.spatialRateScaling", "greater than 0 and at most 1", ly.SpatialRateScaling)
	}

	e := t.Encoder
	c.atLeast("encoder.packetOverheadBytes", float64(e.PacketOverheadBytes), 0)
	c.between("encoder.maxRetransmissionShare", e.MaxRetransmissionShare, 0, 1)
	c.duration("encoder.overshootWindow", e.OvershootWindow, false)
	c.atLeast("encoder.layoutChangeFrames", float64(e.LayoutChangeFrames), 0)
	c.atLeast("encoder.layoutChangeFactor", e.LayoutChangeFactor, 1)
	switch e.DegradationPreference {
	case MaintainFramerate, MaintainResolution, Balanced, MaintainFramerateAndResolution:
	default:
		c.fail("encoder.degradationPreference", fmt.Sprintf("one of %s, %s, %s or %s", MaintainFramerate, MaintainResolution, Balanced, MaintainFramerateAndResolution), e.DegradationPreference)
	}
	fd := e.FrameDropper
	c.duration("encoder.frameDropper.initialBuffer", fd.InitialBuffer, true)
	c.duration("encoder.frameDropper.optimalBuffer", fd.OptimalBuffer, true)
	c.duration("encoder.frameDropper.maxBuffer", fd.MaxBuffer, false)
	c.between("encoder.frameDropper.dropThresholdPercent", fd.DropThresholdPercent, 0, 100)
	qs := e.QualityScaler
	c.between("encoder.qualityScaler.lowQP", float64(qs.LowQP), 0, 255)
	c.between("encoder.qualityScaler.highQP", float64(qs.HighQP), float64(qs.LowQP), 255)
	c.duration("encoder.qualityScaler.checkPeriod", qs.CheckPeriod, false)
	c.positive("encoder.qualityScaler.slowerCheckFactor", qs.SlowerCheckFactor)
	c.atLeast("encoder.qualityScaler.minFrames", float64(qs.MinFrames), 0)
	c.between("encoder.qualityScaler.dropPercent", float64(qs.DropPercent), 0, 100)
	if !(qs.FastAlpha > 0 && qs.FastAlpha <= 1) {
		c.fail("encoder.qualityScaler.fastAlpha", "greater than 0 and at most 1", qs.FastAlpha)
	}
	if !(qs.SlowAlpha > 0 && qs.SlowAlpha <= 1) {
		c.fail("encoder.qualityScaler.slowAlpha", "greater than 0 and at most 1", qs.SlowAlpha)
	}

	rc := t.Receiver
	c.duration("receiver.keyframeRequest.startupWait", rc.KeyframeRequest.StartupWait, false)
	c.duration("receiver.keyframeRequest.stallWait", rc.KeyframeRequest.StallWait, false)
	c.duration("receiver.keyframeRequest.retryInterval", rc.KeyframeRequest.RetryInterval, false)
	c.duration("receiver.keyframeRequest.inactivityTimeout", rc.KeyframeRequest.InactivityTimeout, false)
	c.duration("receiver.reorderHold", rc.ReorderHold, true)
	c.atLeast("receiver.maxPendingPictures", float64(rc.MaxPendingPictures), 1)
	c.duration("receiver.timerInterval", rc.TimerInterval, false)

	return errors.Join(c.errs...)
}
