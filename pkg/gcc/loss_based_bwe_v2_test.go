package gcc

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	lbObservationDurationLowerBound = int64(250_000)
	lbDelayedIncreaseWindow         = int64(300_000)
	lbMaxIncreaseFactor             = 1.5
	lbPacketSize                    = 15_000
	lbMaxLoops                      = 10_000
)

func kbps(v int64) int64 { return v * 1000 }

func lossBasedTrial(t *testing.T, trial string) *lossBasedConfig {
	t.Helper()
	c := defaultLossBasedConfig()
	enabled := true
	for _, field := range strings.Split(trial, ",") {
		if field == "" {
			continue
		}
		key, value, _ := strings.Cut(field, ":")
		number := func() float64 {
			v, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("%s: %v", field, err)
			}
			return v
		}
		integer := func() int {
			v, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("%s: %v", field, err)
			}
			return v
		}
		boolean := func() bool {
			v, err := strconv.ParseBool(value)
			if err != nil {
				t.Fatalf("%s: %v", field, err)
			}
			return v
		}
		rate := func() int64 {
			v, err := strconv.ParseFloat(strings.TrimSuffix(value, "kbps"), 64)
			if err != nil || !strings.HasSuffix(value, "kbps") {
				t.Fatalf("%s: not a kbps rate", field)
			}
			return int64(v * 1000)
		}
		duration := func() time.Duration {
			v, err := time.ParseDuration(value)
			if err != nil {
				t.Fatalf("%s: %v", field, err)
			}
			return v
		}
		switch key {
		case "Enabled":
			enabled = boolean()
		case "BwRampupUpperBoundFactor":
			c.bandwidthRampupUpperBoundFactor = number()
		case "BwRampupUpperBoundInHoldFactor":
			c.bandwidthRampupUpperBoundFactorInHold = number()
		case "BwRampupUpperBoundHoldThreshold":
			c.bandwidthRampupHoldThreshold = number()
		case "CandidateFactors":
			c.candidateFactors = nil
			for _, f := range strings.Split(value, "|") {
				v, err := strconv.ParseFloat(f, 64)
				if err != nil {
					t.Fatalf("%s: %v", field, err)
				}
				c.candidateFactors = append(c.candidateFactors, v)
			}
		case "HigherBwBiasFactor":
			c.higherBandwidthBiasFactor = number()
		case "InherentLossLowerBound":
			c.inherentLossLowerBound = number()
		case "LossThresholdOfHighBandwidthPreference":
			c.lossThresholdOfHighBandwidthPreference = number()
		case "InherentLossUpperBoundBwBalance":
			c.inherentLossUpperBoundBandwidthBalance = rate()
		case "InherentLossUpperBoundOffset":
			c.inherentLossUpperBoundOffset = number()
		case "InitialInherentLossEstimate":
			c.initialInherentLossEstimate = number()
		case "NewtonIterations":
			c.newtonIterations = integer()
		case "NewtonStepSize":
			c.newtonStepSize = number()
		case "AckedRateCandidate":
			c.appendAcknowledgedRateCandidate = boolean()
		case "DelayBasedCandidate":
			c.appendDelayBasedEstimateCandidate = boolean()
		case "UpperBoundCandidateInAlr":
			c.appendUpperBoundCandidateInALR = boolean()
		case "ObservationDurationLowerBound":
			c.observationDurationLowerBound = duration()
		case "ObservationWindowSize":
			c.observationWindowSize = integer()
		case "SendingRateSmoothingFactor":
			c.sendingRateSmoothingFactor = number()
		case "InstantUpperBoundTemporalWeightFactor":
			c.instantUpperBoundTemporalWeightFactor = number()
		case "InstantUpperBoundBwBalance":
			c.instantUpperBoundBandwidthBalance = rate()
		case "InstantUpperBoundLossOffset":
			c.instantUpperBoundLossOffset = number()
		case "TemporalWeightFactor":
			c.temporalWeightFactor = number()
		case "MaxIncreaseFactor":
			c.maxIncreaseFactor = number()
		case "DelayedIncreaseWindow":
			c.delayedIncreaseWindow = duration()
		case "NotIncreaseIfInherentLossLessThanAverageLoss":
			c.notIncreaseIfInherentLossLessThanAverageLoss = boolean()
		case "UseInStartPhase":
			c.useInStartPhase = boolean()
		case "MinNumObservations":
			c.minNumObservations = integer()
		case "LowerBoundByAckedRateFactor":
			c.lowerBoundByAckedRateFactor = number()
		case "HoldDurationFactor":
			c.holdDurationFactor = number()
		case "UseByteLossRate":
			c.useByteLossRate = boolean()
		case "PaddingDuration":
			c.paddingDuration = duration()
		case "BoundBestCandidate":
			c.boundBestCandidate = boolean()
		default:
			t.Fatalf("unknown key %s", key)
		}
	}
	if !enabled {
		return nil
	}
	return &c
}

func lbConfig(t *testing.T, enabled, valid bool) *lossBasedBweV2 {
	t.Helper()
	trial := "Enabled:false"
	if enabled {
		trial = "Enabled:true"
	}
	if valid {
		trial += ",BwRampupUpperBoundFactor:1.2"
	} else {
		trial += ",BwRampupUpperBoundFactor:0.0"
	}
	trial += ",CandidateFactors:1.1|1.0|0.95,HigherBwBiasFactor:0.01," +
		"InherentLossLowerBound:0.001,InherentLossUpperBoundBwBalance:14kbps," +
		"InherentLossUpperBoundOffset:0.9,InitialInherentLossEstimate:0.01," +
		"NewtonIterations:2,NewtonStepSize:0.4,ObservationWindowSize:15," +
		"SendingRateSmoothingFactor:0.01," +
		"InstantUpperBoundTemporalWeightFactor:0.97," +
		"InstantUpperBoundBwBalance:90kbps," +
		"InstantUpperBoundLossOffset:0.1,TemporalWeightFactor:0.98," +
		"MinNumObservations:1"
	trial += fmt.Sprintf(",ObservationDurationLowerBound:%dms", lbObservationDurationLowerBound/1000)
	trial += fmt.Sprintf(",MaxIncreaseFactor:%f", lbMaxIncreaseFactor)
	trial += fmt.Sprintf(",DelayedIncreaseWindow:%dms", lbDelayedIncreaseWindow/1000)
	return newLossBasedBweV2(lossBasedTrial(t, trial))
}

func lbShortObservation(t *testing.T, custom string) *lossBasedBweV2 {
	t.Helper()
	return newLossBasedBweV2(lossBasedTrial(t, "MinNumObservations:1,ObservationWindowSize:2,"+custom))
}

type lbFeedback struct{ sequence int64 }

func (f *lbFeedback) next() int64 {
	f.sequence++
	return f.sequence - 1
}

func (f *lbFeedback) received(first int64) []lossPacketResult {
	return []lossPacketResult{
		{sequence: f.next(), size: lbPacketSize, sendTime: first, received: true},
		{sequence: f.next(), size: lbPacketSize, sendTime: first + lbObservationDurationLowerBound, received: true},
	}
}

func (f *lbFeedback) tenPercentLoss(first, lostSize int64) []lossPacketResult {
	packets := make([]lossPacketResult, 10)
	for i := range packets {
		packets[i] = lossPacketResult{sequence: f.next(), size: lbPacketSize, sendTime: first + int64(i)*lbObservationDurationLowerBound, received: true}
	}
	packets[9].received = false
	packets[9].size = lostSize
	return packets
}

func (f *lbFeedback) fiftyPercentLoss(first int64) []lossPacketResult {
	return []lossPacketResult{
		{sequence: f.next(), size: lbPacketSize, sendTime: first, received: true},
		{sequence: f.next(), size: lbPacketSize, sendTime: first + lbObservationDurationLowerBound},
	}
}

func (f *lbFeedback) fullLoss(first int64, packets int) []lossPacketResult {
	results := make([]lossPacketResult, packets)
	for i := range packets - 1 {
		results[i] = lossPacketResult{sequence: f.next(), size: lbPacketSize, sendTime: first + int64(i)*10_000}
	}
	results[packets-1] = lossPacketResult{sequence: f.next(), size: lbPacketSize, sendTime: first + lbObservationDurationLowerBound}
	return results
}

func lbEstimate(l *lossBasedBweV2) int64 { return l.lossBasedResult().bandwidthEstimate }

func lbState(l *lossBasedBweV2) lossBasedState { return l.lossBasedResult().state }

func TestLossBasedDefaultsAreCreateConfigDefaults(t *testing.T) {
	c := defaultLossBasedConfig()
	if !c.valid() {
		t.Fatal("defaults are not a valid configuration")
	}
	l := newLossBasedBweV2(&c)
	if !l.enabled() || l.ready() || len(l.observations) != 15 || l.lastHoldInfo.duration != 300_000 || l.currentBestEstimate.inherentLoss != 0.01 {
		t.Fatalf("estimator from defaults: %+v", l)
	}
}

func TestLossBasedEnabledWhenGivenValidConfigurationValues(t *testing.T) {
	if !lbConfig(t, true, true).enabled() {
		t.Fatal("disabled")
	}
}

func TestLossBasedDisabledWhenGivenDisabledConfiguration(t *testing.T) {
	if lbConfig(t, false, true).enabled() {
		t.Fatal("enabled")
	}
}

func TestLossBasedDisabledWhenGivenNonValidConfigurationValues(t *testing.T) {
	if lbConfig(t, true, false).enabled() {
		t.Fatal("enabled")
	}
}

func TestLossBasedDisabledWhenGivenNonPositiveCandidateFactor(t *testing.T) {
	for _, trial := range []string{"CandidateFactors:-1.3|1.1", "CandidateFactors:0.0|1.1"} {
		if newLossBasedBweV2(lossBasedTrial(t, trial)).enabled() {
			t.Fatalf("%s: enabled", trial)
		}
	}
}

func TestLossBasedDisabledWhenGivenConfigurationThatDoesNotAllowGeneratingCandidates(t *testing.T) {
	if newLossBasedBweV2(lossBasedTrial(t, "CandidateFactors:1.0,AckedRateCandidate:false,DelayBasedCandidate:false")).enabled() {
		t.Fatal("enabled")
	}
}

func TestLossBasedReturnsDelayBasedEstimateWhenDisabled(t *testing.T) {
	for _, l := range []*lossBasedBweV2{lbConfig(t, false, true), lbConfig(t, true, false)} {
		l.updateBandwidthEstimate(nil, kbps(100), false)
		if lbEstimate(l) != kbps(100) {
			t.Fatalf("estimate %d", lbEstimate(l))
		}
	}
}

func TestLossBasedBandwidthEstimateGivenInitializationAndThenFeedback(t *testing.T) {
	var f lbFeedback
	l := lbConfig(t, true, true)
	l.setBandwidthEstimate(kbps(600))
	l.updateBandwidthEstimate(f.received(0), plusInfinity, false)
	if !l.ready() || !isFinite(lbEstimate(l)) {
		t.Fatalf("ready %v estimate %d", l.ready(), lbEstimate(l))
	}
}

func TestLossBasedNoBandwidthEstimateGivenNoInitialization(t *testing.T) {
	var f lbFeedback
	l := lbConfig(t, true, true)
	l.updateBandwidthEstimate(f.received(0), plusInfinity, false)
	if l.ready() || lbEstimate(l) != plusInfinity {
		t.Fatalf("ready %v estimate %d", l.ready(), lbEstimate(l))
	}
}

func TestLossBasedNoBandwidthEstimateGivenNotEnoughFeedback(t *testing.T) {
	notEnough := []lossPacketResult{
		{size: 15_000, sendTime: 0, received: true},
		{size: 15_000, sendTime: lbObservationDurationLowerBound / 2, received: true},
	}
	l := lbConfig(t, true, true)
	l.setBandwidthEstimate(kbps(600))
	if l.ready() || lbEstimate(l) != plusInfinity {
		t.Fatal("ready before feedback")
	}
	l.updateBandwidthEstimate(notEnough, plusInfinity, false)
	if l.ready() || lbEstimate(l) != plusInfinity {
		t.Fatal("ready after a too short observation")
	}
}

func TestLossBasedSetValueIsTheEstimateUntilAdditionalFeedbackHasBeenReceived(t *testing.T) {
	var f lbFeedback
	first, second := f.received(0), f.received(2*lbObservationDurationLowerBound)
	l := lbConfig(t, true, true)
	l.setBandwidthEstimate(kbps(600))
	l.updateBandwidthEstimate(first, plusInfinity, false)
	if lbEstimate(l) == kbps(600) {
		t.Fatal("estimate unchanged by feedback")
	}
	l.setBandwidthEstimate(kbps(600))
	if lbEstimate(l) != kbps(600) {
		t.Fatal("set value is not the estimate")
	}
	l.updateBandwidthEstimate(second, plusInfinity, false)
	if lbEstimate(l) == kbps(600) {
		t.Fatal("estimate unchanged by more feedback")
	}
}

func TestLossBasedSetAcknowledgedBitrateOnlyAffectsTheBweWhenAdditionalFeedbackIsGiven(t *testing.T) {
	var f lbFeedback
	first, second := f.received(0), f.received(2*lbObservationDurationLowerBound)
	l1, l2 := lbConfig(t, true, true), lbConfig(t, true, true)
	l1.setBandwidthEstimate(kbps(600))
	l2.setBandwidthEstimate(kbps(600))
	l1.updateBandwidthEstimate(first, plusInfinity, false)
	l2.updateBandwidthEstimate(first, plusInfinity, false)
	if lbEstimate(l1) != kbps(660) {
		t.Fatalf("estimate %d, want 660 kbps", lbEstimate(l1))
	}
	l1.setAcknowledgedBitrate(kbps(900))
	if lbEstimate(l1) != kbps(660) {
		t.Fatalf("acknowledged rate changed the estimate to %d", lbEstimate(l1))
	}
	l1.updateBandwidthEstimate(second, plusInfinity, false)
	l2.updateBandwidthEstimate(second, plusInfinity, false)
	if lbEstimate(l1) == lbEstimate(l2) {
		t.Fatal("acknowledged rate had no effect")
	}
}

func TestLossBasedBandwidthEstimateIsCappedToBeTcpFairGivenTooHighLossRate(t *testing.T) {
	var f lbFeedback
	l := lbConfig(t, true, true)
	l.setBandwidthEstimate(kbps(600))
	l.updateBandwidthEstimate(f.fullLoss(0, 2), plusInfinity, false)
	if lbEstimate(l) != kbps(100) {
		t.Fatalf("estimate %d, want 100 kbps", lbEstimate(l))
	}
}

func TestLossBasedBandwidthEstimateCappedByDelayBasedEstimateWhenNetworkNormal(t *testing.T) {
	var f lbFeedback
	first, second := f.received(0), f.received(2*lbObservationDurationLowerBound)
	l := lbConfig(t, true, true)
	l.setBandwidthEstimate(kbps(600))
	l.updateBandwidthEstimate(first, plusInfinity, false)
	if lbEstimate(l) <= kbps(600) {
		t.Fatalf("estimate %d did not increase", lbEstimate(l))
	}
	l.updateBandwidthEstimate(second, kbps(500), false)
	if lbEstimate(l) != kbps(500) {
		t.Fatalf("estimate %d, want the delay-based 500 kbps", lbEstimate(l))
	}
}

func TestLossBasedUseAckedBitrateForEmegencyBackOff(t *testing.T) {
	var f lbFeedback
	first, second := f.fiftyPercentLoss(0), f.fullLoss(2*lbObservationDurationLowerBound, 2)
	l := lbConfig(t, true, true)
	l.setBandwidthEstimate(kbps(600))
	acked := kbps(300)
	l.setAcknowledgedBitrate(acked)
	l.updateBandwidthEstimate(first, plusInfinity, false)
	l.updateBandwidthEstimate(second, plusInfinity, false)
	if lbEstimate(l) > acked {
		t.Fatalf("estimate %d above the acknowledged %d", lbEstimate(l), acked)
	}
}

func TestLossBasedNoBweChangeIfObservationDurationUnchanged(t *testing.T) {
	var f lbFeedback
	feedback := f.received(0)
	l := lbConfig(t, true, true)
	l.setBandwidthEstimate(kbps(600))
	l.setAcknowledgedBitrate(kbps(300))
	l.updateBandwidthEstimate(feedback, plusInfinity, false)
	estimate := lbEstimate(l)
	l.updateBandwidthEstimate(feedback, plusInfinity, false)
	if lbEstimate(l) != estimate {
		t.Fatalf("estimate changed from %d to %d", estimate, lbEstimate(l))
	}
}

func TestLossBasedNoBweChangeIfObservationDurationIsSmall(t *testing.T) {
	for _, exact := range []bool{true, false} {
		var f lbFeedback
		first, second := f.received(0), f.received(lbObservationDurationLowerBound-1_000)
		l := lbConfig(t, true, true)
		l.setBandwidthEstimate(kbps(600))
		l.updateBandwidthEstimate(first, plusInfinity, false)
		estimate := lbEstimate(l)
		l.updateBandwidthEstimate(second, plusInfinity, false)
		if got := lbEstimate(l); got > estimate || exact && got != estimate {
			t.Fatalf("estimate changed from %d to %d", estimate, got)
		}
	}
}

func TestLossBasedIncreaseToDelayBasedEstimateIfNoLossOrDelayIncrease(t *testing.T) {
	var f lbFeedback
	first, second := f.received(0), f.received(2*lbObservationDurationLowerBound)
	l := lbConfig(t, true, true)
	delayBased := kbps(5000)
	l.setBandwidthEstimate(kbps(600))
	l.updateBandwidthEstimate(first, delayBased, false)
	if lbEstimate(l) != delayBased {
		t.Fatalf("estimate %d", lbEstimate(l))
	}
	l.updateBandwidthEstimate(second, delayBased, false)
	if lbEstimate(l) != delayBased {
		t.Fatalf("estimate %d", lbEstimate(l))
	}
}

func TestLossBasedIncreaseByHoldFactorAfterLossBasedBweBacksOff(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "")
	delayBased := kbps(5000)
	l.setBandwidthEstimate(kbps(600))
	l.setAcknowledgedBitrate(kbps(100))
	l.updateBandwidthEstimate(f.fullLoss(0, 2), delayBased, false)
	atLoss := lbEstimate(l)
	for count := int64(2); lbState(l) != lossBasedIncreaseUsingPadding; count++ {
		if count > lbMaxLoops {
			t.Fatal("never increased using padding")
		}
		l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound*count), delayBased, false)
	}
	if lbEstimate(l) != scaled(atLoss, 1.2) {
		t.Fatalf("estimate %d after recovery, want %d", lbEstimate(l), scaled(atLoss, 1.2))
	}
}

func TestLossBasedStateIsDelayBasedEstimateAfterNetworkRecovering(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "CandidateFactors:100|1|0.5,InstantUpperBoundBwBalance:10000kbps,MaxIncreaseFactor:100,NotIncreaseIfInherentLossLessThanAverageLoss:false")
	delayBased := kbps(600)
	l.setBandwidthEstimate(kbps(600))
	l.setAcknowledgedBitrate(kbps(300))
	l.updateBandwidthEstimate(f.fullLoss(0, 2), delayBased, false)
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after loss", lbState(l))
	}
	for i := int64(1); i <= 2; i++ {
		l.setAcknowledgedBitrate(kbps(600))
		l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound*i), delayBased, false)
		if lbState(l) != lossBasedDelayBasedEstimate {
			t.Fatalf("state %v after recovery %d", lbState(l), i)
		}
	}
}

func TestLossBasedStateIsNotDelayBasedEstimateIfDelayBasedEstimateInfinite(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "CandidateFactors:100|1|0.5,InstantUpperBoundBwBalance:10000kbps,MaxIncreaseFactor:100")
	l.setBandwidthEstimate(kbps(600))
	l.updateBandwidthEstimate(f.fullLoss(0, 2), plusInfinity, false)
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after loss", lbState(l))
	}
	l.setAcknowledgedBitrate(kbps(600))
	l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound), plusInfinity, false)
	if lbState(l) == lossBasedDelayBasedEstimate {
		t.Fatal("delay-based state without a delay-based estimate")
	}
}

func TestLossBasedIncreaseByFactorOfAckedBitrateAfterLossBasedBweBacksOff(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "LossThresholdOfHighBandwidthPreference:0.99,BwRampupUpperBoundFactor:1.2,InstantUpperBoundBwBalance:10000kbps,")
	delayBased := kbps(5000)
	l.setBandwidthEstimate(kbps(600))
	l.setAcknowledgedBitrate(kbps(300))
	l.updateBandwidthEstimate(f.fullLoss(0, 2), delayBased, false)
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after loss", lbState(l))
	}
	estimate := lbEstimate(l)
	if kbpsRounded(estimate) >= 600 {
		t.Fatalf("estimate %d did not decrease", estimate)
	}
	l.setAcknowledgedBitrate(scaled(estimate, 0.9))
	count := int64(1)
	for lbState(l) != lossBasedIncreaseUsingPadding {
		if count > lbMaxLoops {
			t.Fatal("never increased using padding")
		}
		l.updateBandwidthEstimate(f.received(count*lbObservationDurationLowerBound), delayBased, false)
		count++
	}
	result := lbEstimate(l)
	if want := scaled(scaled(estimate, 0.9), 1.2); result != want {
		t.Fatalf("estimate %d, want acked x 1.2 = %d", result, want)
	}
	l.setAcknowledgedBitrate(scaled(estimate, 0.9))
	l.updateBandwidthEstimate(f.received(count*lbObservationDurationLowerBound), delayBased, false)
	if lbEstimate(l) != result {
		t.Fatalf("estimate decreased without loss: %d", lbEstimate(l))
	}
}

func TestLossBasedEnsureIncreaseEvenIfAckedBitrateBound(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "LossThresholdOfHighBandwidthPreference:0.99,BwRampupUpperBoundFactor:1.2,InstantUpperBoundBwBalance:10000kbps,")
	delayBased := kbps(5000)
	l.setBandwidthEstimate(kbps(600))
	l.setAcknowledgedBitrate(kbps(300))
	l.updateBandwidthEstimate(f.fullLoss(0, 2), delayBased, false)
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after loss", lbState(l))
	}
	estimate := lbEstimate(l)
	if kbpsRounded(estimate) >= 600 {
		t.Fatalf("estimate %d did not decrease", estimate)
	}
	l.setAcknowledgedBitrate(estimate / 2)
	for count := int64(1); lbState(l) != lossBasedIncreaseUsingPadding; count++ {
		if count > lbMaxLoops {
			t.Fatal("never increased using padding")
		}
		l.updateBandwidthEstimate(f.received(count*lbObservationDurationLowerBound), delayBased, false)
	}
	if lbEstimate(l) != estimate+1 {
		t.Fatalf("estimate %d, want %d + 1 bps", lbEstimate(l), estimate)
	}
}

func TestLossBasedEstimateBitrateIsBoundedDuringDelayedWindowAfterLossBasedBweBacksOff(t *testing.T) {
	var f lbFeedback
	first := f.received(0)
	second := f.fiftyPercentLoss(lbDelayedIncreaseWindow - 2_000)
	third := f.received(lbDelayedIncreaseWindow - 1_000)
	l := lbConfig(t, true, true)
	delayBased := kbps(5000)
	l.setBandwidthEstimate(kbps(600))
	l.setAcknowledgedBitrate(kbps(300))
	l.updateBandwidthEstimate(first, delayBased, false)
	l.setAcknowledgedBitrate(kbps(5000))
	l.updateBandwidthEstimate(second, delayBased, false)
	estimate := lbEstimate(l)
	l.updateBandwidthEstimate(third, delayBased, false)
	if lbEstimate(l) != estimate {
		t.Fatalf("estimate %d within the delayed-increase window, want %d", lbEstimate(l), estimate)
	}
}

func TestLossBasedKeepIncreasingEstimateAfterDelayedIncreaseWindow(t *testing.T) {
	var f lbFeedback
	first := f.received(0)
	second := f.received(lbDelayedIncreaseWindow - 1_000)
	third := f.received(lbDelayedIncreaseWindow + 1_000)
	l := lbConfig(t, true, true)
	delayBased := kbps(5000)
	l.setBandwidthEstimate(kbps(600))
	l.setAcknowledgedBitrate(kbps(300))
	l.updateBandwidthEstimate(first, delayBased, false)
	l.setAcknowledgedBitrate(kbps(5000))
	l.updateBandwidthEstimate(second, delayBased, false)
	estimate := lbEstimate(l)
	l.updateBandwidthEstimate(third, delayBased, false)
	if lbEstimate(l) < estimate {
		t.Fatalf("estimate %d below %d after the window", lbEstimate(l), estimate)
	}
}

func TestLossBasedNotIncreaseIfInherentLossLessThanAverageLoss(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "CandidateFactors:1.2,NotIncreaseIfInherentLossLessThanAverageLoss:true")
	l.setBandwidthEstimate(kbps(600))
	l.updateBandwidthEstimate(f.tenPercentLoss(0, lbPacketSize), plusInfinity, false)
	l.updateBandwidthEstimate(f.tenPercentLoss(lbObservationDurationLowerBound, lbPacketSize), plusInfinity, false)
	if lbEstimate(l) != kbps(600) {
		t.Fatalf("estimate %d, want 600 kbps", lbEstimate(l))
	}
}

func TestLossBasedSelectsCandidateByLossThresholdOfHighBandwidthPreference(t *testing.T) {
	for _, tc := range []struct {
		trial  string
		higher bool
	}{
		{"LossThresholdOfHighBandwidthPreference:0.20,NotIncreaseIfInherentLossLessThanAverageLoss:false", true},
		{"LossThresholdOfHighBandwidthPreference:0.05", false},
	} {
		var f lbFeedback
		l := lbShortObservation(t, tc.trial)
		delayBased := kbps(5000)
		l.setBandwidthEstimate(kbps(600))
		l.updateBandwidthEstimate(f.tenPercentLoss(0, lbPacketSize), delayBased, false)
		l.updateBandwidthEstimate(f.tenPercentLoss(lbObservationDurationLowerBound, lbPacketSize), delayBased, false)
		if got := lbEstimate(l); tc.higher && got <= kbps(600) || !tc.higher && got >= kbps(600) {
			t.Fatalf("%s: estimate %d", tc.trial, got)
		}
	}
}

func TestLossBasedEstimateIsNotHigherThanMaxBitrate(t *testing.T) {
	var f lbFeedback
	l := lbConfig(t, true, true)
	l.setMinMaxBitrate(kbps(10), kbps(1000))
	l.setBandwidthEstimate(kbps(1000))
	l.updateBandwidthEstimate(f.received(0), plusInfinity, false)
	if lbEstimate(l) > kbps(1000) {
		t.Fatalf("estimate %d above the maximum", lbEstimate(l))
	}
}

func TestLossBasedBackOffToAckedRateOnlyIfNotInAlr(t *testing.T) {
	for _, inALR := range []bool{true, false} {
		var f lbFeedback
		l := lbShortObservation(t, "InstantUpperBoundBwBalance:100kbps")
		l.setMinMaxBitrate(kbps(10), kbps(1000000))
		l.setBandwidthEstimate(kbps(600))
		acked := kbps(100)
		l.setAcknowledgedBitrate(acked)
		l.updateBandwidthEstimate(f.fullLoss(0, 2), kbps(5000), inALR)
		got := lbEstimate(l)
		if inALR && (got <= acked || got >= kbps(600)) || !inALR && got != acked {
			t.Fatalf("in ALR %v: estimate %d", inALR, got)
		}
	}
}

func TestLossBasedReadyToUseInStartPhase(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "UseInStartPhase:true")
	if l.readyToUseInStartPhase() {
		t.Fatal("ready without transport feedback")
	}
	l.updateBandwidthEstimate(f.received(0), kbps(600), false)
	if !l.readyToUseInStartPhase() {
		t.Fatal("not ready after feedback")
	}
}

func TestLossBasedBoundEstimateByAckedRate(t *testing.T) {
	for _, tc := range []struct {
		factor  string
		boundBy bool
	}{{"1.0", true}, {"0.0", false}} {
		var f lbFeedback
		l := lbShortObservation(t, "LowerBoundByAckedRateFactor:"+tc.factor)
		l.setMinMaxBitrate(kbps(10), kbps(1000000))
		l.setBandwidthEstimate(kbps(600))
		l.setAcknowledgedBitrate(kbps(500))
		l.updateBandwidthEstimate(f.fullLoss(0, 2), plusInfinity, false)
		if got := lbEstimate(l); tc.boundBy && got != kbps(500) || !tc.boundBy && got >= kbps(500) {
			t.Fatalf("factor %s: estimate %d", tc.factor, got)
		}
	}
}

func TestLossBasedHasDecreaseStateBecauseOfUpperBound(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "CandidateFactors:1.0,InstantUpperBoundBwBalance:10kbps")
	l.setMinMaxBitrate(kbps(10), kbps(1000000))
	l.setBandwidthEstimate(kbps(500))
	l.setAcknowledgedBitrate(kbps(100))
	l.updateBandwidthEstimate(f.tenPercentLoss(0, lbPacketSize), plusInfinity, false)
	if lbEstimate(l) != kbps(200) || lbState(l) != lossBasedDecreasing {
		t.Fatalf("estimate %d state %v, want 200 kbps decreasing", lbEstimate(l), lbState(l))
	}
}

func TestLossBasedHasIncreaseStateBecauseOfLowerBound(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "CandidateFactors:1.0,LowerBoundByAckedRateFactor:10.0")
	l.setMinMaxBitrate(kbps(10), kbps(1000000))
	l.setBandwidthEstimate(kbps(500))
	l.setAcknowledgedBitrate(kbps(1))
	l.updateBandwidthEstimate(f.fiftyPercentLoss(0), plusInfinity, false)
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after loss", lbState(l))
	}
	l.setAcknowledgedBitrate(kbps(200))
	l.updateBandwidthEstimate(f.fiftyPercentLoss(lbObservationDurationLowerBound*2), plusInfinity, false)
	if lbEstimate(l) != kbps(200)*10 || lbState(l) != lossBasedIncreaseUsingPadding {
		t.Fatalf("estimate %d state %v, want 2000 kbps increasing using padding", lbEstimate(l), lbState(l))
	}
}

func TestLossBasedEstimateIncreaseSlowlyFromInstantUpperBoundInAlrIfFieldTrial(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "UpperBoundCandidateInAlr:true")
	l.setBandwidthEstimate(kbps(1000))
	l.setAcknowledgedBitrate(kbps(150))
	l.updateBandwidthEstimate(f.fiftyPercentLoss(0), plusInfinity, true)
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after loss", lbState(l))
	}
	afterLoss := lbEstimate(l)
	for count := int64(1); count <= 3; count++ {
		l.updateBandwidthEstimate(f.received(count*lbObservationDurationLowerBound), plusInfinity, true)
	}
	if lbEstimate(l) >= 2*afterLoss {
		t.Fatalf("estimate %d doubled from %d", lbEstimate(l), afterLoss)
	}
}

func TestLossBasedHasDelayBasedStateIfLossBasedBweIsMax(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "")
	l.setMinMaxBitrate(kbps(10), kbps(1000))
	l.updateBandwidthEstimate(f.received(0), kbps(2000), false)
	if lbState(l) != lossBasedDelayBasedEstimate || lbEstimate(l) != kbps(1000) {
		t.Fatalf("estimate %d state %v", lbEstimate(l), lbState(l))
	}
	l.updateBandwidthEstimate(f.fiftyPercentLoss(lbObservationDurationLowerBound), kbps(2000), false)
	if lbState(l) != lossBasedDecreasing || lbEstimate(l) >= kbps(1000) {
		t.Fatalf("estimate %d state %v after loss", lbEstimate(l), lbState(l))
	}
	for count := int64(2); lbState(l) != lossBasedDelayBasedEstimate; count++ {
		if count > lbMaxLoops {
			t.Fatal("never returned to the delay-based state")
		}
		l.updateBandwidthEstimate(f.received(count*lbObservationDurationLowerBound), kbps(2000), false)
	}
	if lbEstimate(l) != kbps(1000) {
		t.Fatalf("estimate %d, want the 1000 kbps maximum", lbEstimate(l))
	}
}

func TestLossBasedIncreaseUsingPaddingStateIfFieldTrial(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "PaddingDuration:1000ms")
	l.setBandwidthEstimate(kbps(2500))
	l.updateBandwidthEstimate(f.fiftyPercentLoss(0), plusInfinity, false)
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after loss", lbState(l))
	}
	for count := int64(1); lbState(l) != lossBasedIncreaseUsingPadding; count++ {
		if count > lbMaxLoops {
			t.Fatal("never increased using padding")
		}
		l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound*count), plusInfinity, false)
	}
}

func TestLossBasedBestCandidateResetsToUpperBoundInFieldTrial(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "PaddingDuration:1000ms,BoundBestCandidate:true")
	l.setBandwidthEstimate(kbps(2500))
	l.updateBandwidthEstimate(f.fiftyPercentLoss(0), plusInfinity, true)
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after loss", lbState(l))
	}
	afterLoss := lbEstimate(l)
	l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound), plusInfinity, true)
	l.updateBandwidthEstimate(f.received(2*lbObservationDurationLowerBound), plusInfinity, true)
	if lbState(l) != lossBasedIncreaseUsingPadding || math.Abs(float64(kbpsRounded(lbEstimate(l))-kbpsRounded(afterLoss))) > 100 {
		t.Fatalf("estimate %d state %v, want near %d increasing using padding", lbEstimate(l), lbState(l), afterLoss)
	}
}

func TestLossBasedDecreaseToAckedCandidateIfPaddingInAlr(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "PaddingDuration:1000ms,InstantUpperBoundBwBalance:10000kbps")
	l.setBandwidthEstimate(kbps(1000))
	id := int64(0)
	for ; lbState(l) != lossBasedDecreasing; id++ {
		if id > lbMaxLoops {
			t.Fatal("never decreased")
		}
		l.updateBandwidthEstimate(f.fullLoss(lbObservationDurationLowerBound*id, 2), plusInfinity, true)
	}
	for ; lbState(l) != lossBasedIncreaseUsingPadding; id++ {
		if id > lbMaxLoops {
			t.Fatal("never increased using padding")
		}
		l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound*id), plusInfinity, true)
	}
	if lbEstimate(l) <= kbps(900) {
		t.Fatalf("estimate %d while padding", lbEstimate(l))
	}
	l.setAcknowledgedBitrate(kbps(100))
	l.updateBandwidthEstimate(f.fullLoss(lbObservationDurationLowerBound*id, 2), plusInfinity, true)
	if lbState(l) != lossBasedDecreasing || lbEstimate(l) != kbps(100) {
		t.Fatalf("estimate %d state %v, want the acknowledged 100 kbps", lbEstimate(l), lbState(l))
	}
}

func TestLossBasedDecreaseAfterPadding(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "PaddingDuration:1000ms,BwRampupUpperBoundFactor:2.0")
	l.setBandwidthEstimate(kbps(2500))
	acked := kbps(51)
	l.setAcknowledgedBitrate(acked)
	l.updateBandwidthEstimate(f.fiftyPercentLoss(0), plusInfinity, false)
	if lbState(l) != lossBasedDecreasing || lbEstimate(l) != acked {
		t.Fatalf("estimate %d state %v after loss", lbEstimate(l), lbState(l))
	}
	l.setAcknowledgedBitrate(kbps(26))
	id := int64(1)
	for ; lbState(l) != lossBasedIncreaseUsingPadding; id++ {
		if id > lbMaxLoops {
			t.Fatal("never increased using padding")
		}
		l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound*id), plusInfinity, false)
	}
	increased := lbObservationDurationLowerBound * id
	for ; lbState(l) == lossBasedIncreaseUsingPadding; id++ {
		if id > lbMaxLoops {
			t.Fatal("padding never ended")
		}
		l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound*id), plusInfinity, false)
	}
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after padding", lbState(l))
	}
	if decreasing := lbObservationDurationLowerBound * (id - 1); decreasing-increased != 1_000_000 {
		t.Fatalf("padding lasted %d us, want 1 s", decreasing-increased)
	}
}

func TestLossBasedHoldRateNotLowerThanAckedRate(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "HoldDurationFactor:10,LowerBoundByAckedRateFactor:1.0")
	l.setBandwidthEstimate(kbps(2500))
	l.updateBandwidthEstimate(f.fiftyPercentLoss(0), plusInfinity, false)
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after loss", lbState(l))
	}
	l.setAcknowledgedBitrate(kbps(1000))
	l.updateBandwidthEstimate(f.fiftyPercentLoss(lbObservationDurationLowerBound), plusInfinity, false)
	if lbState(l) != lossBasedDecreasing || lbEstimate(l) != kbps(1000) {
		t.Fatalf("estimate %d state %v, want the acknowledged 1000 kbps", lbEstimate(l), lbState(l))
	}
}

func TestLossBasedEstimateNotLowerThanAckedRate(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "LowerBoundByAckedRateFactor:1.0")
	l.setBandwidthEstimate(kbps(2500))
	l.updateBandwidthEstimate(f.fullLoss(0, 2), plusInfinity, false)
	if lbEstimate(l) >= kbps(1000) {
		t.Fatalf("estimate %d after full loss", lbEstimate(l))
	}
	l.setAcknowledgedBitrate(kbps(1000))
	l.updateBandwidthEstimate(f.fullLoss(lbObservationDurationLowerBound, 2), plusInfinity, false)
	if lbEstimate(l) != kbps(1000) {
		t.Fatalf("estimate %d, want the acknowledged 1000 kbps", lbEstimate(l))
	}
	l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound*2), plusInfinity, false)
	l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound*3), plusInfinity, false)
	if lbEstimate(l) <= kbps(1000) {
		t.Fatalf("estimate %d did not recover above the acknowledged rate", lbEstimate(l))
	}
}

func TestLossBasedEndHoldDurationIfDelayBasedEstimateWorks(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "")
	l.setBandwidthEstimate(kbps(2500))
	l.updateBandwidthEstimate(f.fiftyPercentLoss(0), plusInfinity, false)
	if lbState(l) != lossBasedDecreasing {
		t.Fatalf("state %v after loss", lbState(l))
	}
	estimate := lbEstimate(l)
	l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound), estimate+kbps(10), false)
	l.updateBandwidthEstimate(f.received(lbObservationDurationLowerBound*2), estimate+kbps(10), false)
	if lbState(l) != lossBasedDelayBasedEstimate || lbEstimate(l) != estimate+kbps(10) {
		t.Fatalf("estimate %d state %v, want the delay-based %d", lbEstimate(l), lbState(l), estimate+kbps(10))
	}
}

func TestLossBasedUseByteLossRate(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "UseByteLossRate:true")
	l.setBandwidthEstimate(kbps(500))
	l.updateBandwidthEstimate(f.tenPercentLoss(0, lbPacketSize*20), plusInfinity, false)
	if lbState(l) != lossBasedDecreasing || lbEstimate(l) >= kbps(160) {
		t.Fatalf("estimate %d state %v", lbEstimate(l), lbState(l))
	}
}

func TestLossBasedUseByteLossRateIgnoreLossSpike(t *testing.T) {
	var f lbFeedback
	l := newLossBasedBweV2(lossBasedTrial(t, "UseByteLossRate:true,ObservationWindowSize:5"))
	delayBased := kbps(500)
	l.setBandwidthEstimate(delayBased)
	for i := range int64(5) {
		l.updateBandwidthEstimate(f.received(i*lbObservationDurationLowerBound), delayBased, false)
	}
	l.updateBandwidthEstimate(f.fullLoss(5*lbObservationDurationLowerBound, 2), delayBased, false)
	l.updateBandwidthEstimate(f.received(6*lbObservationDurationLowerBound), delayBased, false)
	if lbState(l) != lossBasedDelayBasedEstimate || lbEstimate(l) != delayBased {
		t.Fatalf("estimate %d state %v after one loss spike", lbEstimate(l), lbState(l))
	}
	l.updateBandwidthEstimate(f.fullLoss(7*lbObservationDurationLowerBound, 2), delayBased, false)
	if lbState(l) != lossBasedDecreasing || lbEstimate(l) >= delayBased {
		t.Fatalf("estimate %d state %v after a second spike", lbEstimate(l), lbState(l))
	}
}

func TestLossBasedUseByteLossRateDoesNotIgnoreLossSpikeOnSendBurst(t *testing.T) {
	var f lbFeedback
	l := newLossBasedBweV2(lossBasedTrial(t, "UseByteLossRate:true,ObservationWindowSize:5"))
	delayBased := kbps(500)
	l.setBandwidthEstimate(delayBased)
	for i := range int64(5) {
		l.updateBandwidthEstimate(f.received(i*lbObservationDurationLowerBound), delayBased, false)
	}
	l.updateBandwidthEstimate(f.fullLoss(5*lbObservationDurationLowerBound, 5), delayBased, false)
	if lbState(l) != lossBasedDecreasing || lbEstimate(l) > delayBased {
		t.Fatalf("estimate %d state %v after a lossy burst", lbEstimate(l), lbState(l))
	}
}

func TestLossBasedEstimateDoesNotBackOffDueToPacketReorderingBetweenFeedback(t *testing.T) {
	l := lbShortObservation(t, "")
	start := kbps(2500)
	l.setBandwidthEstimate(start)
	first := []lossPacketResult{
		{sequence: 1, size: lbPacketSize, received: true},
		{sequence: 2, size: lbPacketSize},
		{sequence: 3, size: lbPacketSize, received: true},
	}
	second := []lossPacketResult{
		{sequence: 2, size: lbPacketSize, received: true},
		{sequence: 4, size: lbPacketSize, sendTime: lbObservationDurationLowerBound, received: true},
		{sequence: 5, size: lbPacketSize, received: true},
	}
	l.updateBandwidthEstimate(first, start, false)
	l.updateBandwidthEstimate(second, start, false)
	if lbEstimate(l) != start {
		t.Fatalf("estimate %d after reordering, want %d", lbEstimate(l), start)
	}
}

func TestLossBasedSelectHigherCandidateIfHavingSameObjective(t *testing.T) {
	var f lbFeedback
	l := lbShortObservation(t, "")
	start := kbps(1000)
	l.setBandwidthEstimate(start)
	first, second := f.received(0), f.received(lbObservationDurationLowerBound)
	l.updateBandwidthEstimate(first, start, false)
	delayBased := int64((float64((start+4)/8)*1.02 + 1) * 8)
	l.updateBandwidthEstimate(second, delayBased, false)
	if lbEstimate(l) != delayBased {
		t.Fatalf("estimate %d, want %d", lbEstimate(l), delayBased)
	}
}
