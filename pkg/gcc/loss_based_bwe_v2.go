package gcc

import (
	"math"
	"slices"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

type lossBasedState int

const (
	lossBasedIncreasing lossBasedState = iota
	lossBasedIncreaseUsingPadding
	lossBasedDecreasing
	lossBasedDelayBasedEstimate
)

func (s lossBasedState) String() string {
	switch s {
	case lossBasedIncreasing:
		return "increasing"
	case lossBasedIncreaseUsingPadding:
		return "increaseUsingPadding"
	case lossBasedDecreasing:
		return "decreasing"
	default:
		return "delayBasedEstimate"
	}
}

const (
	plusInfinity  = math.MaxInt64
	minusInfinity = math.MinInt64

	lossBasedInitHoldDuration = 300 * time.Millisecond
	lossBasedMaxHoldDuration  = 60 * time.Second
)

func isFinite(v int64) bool {
	return v != plusInfinity && v != minusInfinity
}

func llround(v float64) int64 {
	return int64(math.Round(v))
}

func scaled(v int64, factor float64) int64 {
	return llround(float64(v) * factor)
}

func addUnits(a, b int64) int64 {
	switch {
	case a == plusInfinity || b == plusInfinity:
		return plusInfinity
	case a == minusInfinity || b == minusInfinity:
		return minusInfinity
	}
	return a + b
}

func subUnits(a, b int64) int64 {
	switch {
	case a == plusInfinity || b == minusInfinity:
		return plusInfinity
	case a == minusInfinity || b == plusInfinity:
		return minusInfinity
	}
	return a - b
}

func unitRatio(a, b int64) float64 {
	return unitFloat(a) / unitFloat(b)
}

func unitFloat(v int64) float64 {
	switch v {
	case plusInfinity:
		return math.Inf(1)
	case minusInfinity:
		return math.Inf(-1)
	}
	return float64(v)
}

func kbpsRounded(bps int64) int64 {
	return (bps + 500) / 1000
}

type lossBasedConfig struct {
	bandwidthRampupUpperBoundFactor              float64
	bandwidthRampupUpperBoundFactorInHold        float64
	bandwidthRampupHoldThreshold                 float64
	rampupAccelerationMaxFactor                  float64
	rampupAccelerationMaxoutTime                 time.Duration
	candidateFactors                             []float64
	higherBandwidthBiasFactor                    float64
	higherLogBandwidthBiasFactor                 float64
	inherentLossLowerBound                       float64
	lossThresholdOfHighBandwidthPreference       float64
	bandwidthPreferenceSmoothingFactor           float64
	inherentLossUpperBoundBandwidthBalance       int64
	inherentLossUpperBoundOffset                 float64
	initialInherentLossEstimate                  float64
	newtonIterations                             int
	newtonStepSize                               float64
	appendAcknowledgedRateCandidate              bool
	appendDelayBasedEstimateCandidate            bool
	appendUpperBoundCandidateInALR               bool
	observationDurationLowerBound                time.Duration
	observationWindowSize                        int
	sendingRateSmoothingFactor                   float64
	instantUpperBoundTemporalWeightFactor        float64
	instantUpperBoundBandwidthBalance            int64
	instantUpperBoundLossOffset                  float64
	temporalWeightFactor                         float64
	bandwidthBackoffLowerBoundFactor             float64
	maxIncreaseFactor                            float64
	delayedIncreaseWindow                        time.Duration
	notIncreaseIfInherentLossLessThanAverageLoss bool
	notUseAckedRateInALR                         bool
	useInStartPhase                              bool
	minNumObservations                           int
	lowerBoundByAckedRateFactor                  float64
	holdDurationFactor                           float64
	useByteLossRate                              bool
	paddingDuration                              time.Duration
	boundBestCandidate                           bool
	medianSendingRateFactor                      float64
}

func defaultLossBasedConfig() lossBasedConfig {
	return lossBasedConfig{
		bandwidthRampupUpperBoundFactor:              1.5,
		bandwidthRampupUpperBoundFactorInHold:        1.2,
		bandwidthRampupHoldThreshold:                 1.3,
		rampupAccelerationMaxFactor:                  0,
		rampupAccelerationMaxoutTime:                 60 * time.Second,
		candidateFactors:                             []float64{1.02, 1.0, 0.95},
		higherBandwidthBiasFactor:                    0.0002,
		higherLogBandwidthBiasFactor:                 0.02,
		inherentLossLowerBound:                       1.0e-3,
		lossThresholdOfHighBandwidthPreference:       0.2,
		bandwidthPreferenceSmoothingFactor:           0.002,
		inherentLossUpperBoundBandwidthBalance:       100_000,
		inherentLossUpperBoundOffset:                 0.05,
		initialInherentLossEstimate:                  0.01,
		newtonIterations:                             1,
		newtonStepSize:                               0.75,
		appendAcknowledgedRateCandidate:              true,
		appendDelayBasedEstimateCandidate:            true,
		appendUpperBoundCandidateInALR:               false,
		observationDurationLowerBound:                250 * time.Millisecond,
		observationWindowSize:                        15,
		sendingRateSmoothingFactor:                   0,
		instantUpperBoundTemporalWeightFactor:        0.9,
		instantUpperBoundBandwidthBalance:            100_000,
		instantUpperBoundLossOffset:                  0.05,
		temporalWeightFactor:                         0.9,
		bandwidthBackoffLowerBoundFactor:             1.0,
		maxIncreaseFactor:                            1.3,
		delayedIncreaseWindow:                        300 * time.Millisecond,
		notIncreaseIfInherentLossLessThanAverageLoss: true,
		notUseAckedRateInALR:                         true,
		useInStartPhase:                              true,
		minNumObservations:                           3,
		lowerBoundByAckedRateFactor:                  1.0,
		holdDurationFactor:                           2.0,
		useByteLossRate:                              true,
		paddingDuration:                              2 * time.Second,
		boundBestCandidate:                           true,
		medianSendingRateFactor:                      2.0,
	}
}

func lossBasedConfigFrom(t tuning.LossBased) *lossBasedConfig {
	if !t.Enabled {
		return nil
	}
	c := defaultLossBasedConfig()
	c.instantUpperBoundBandwidthBalance = int64(t.InstantUpperBoundBwBalanceKbps * 1000)
	c.instantUpperBoundLossOffset = t.InstantUpperBoundLossOffset
	c.inherentLossUpperBoundBandwidthBalance = int64(t.InherentLossUpperBoundBwBalanceKbps * 1000)
	c.lossThresholdOfHighBandwidthPreference = t.LossThresholdOfHighBandwidthPreference
	c.useByteLossRate = t.UseByteLossRate
	c.observationDurationLowerBound = t.ObservationDurationLowerBound
	c.observationWindowSize = t.ObservationWindowSize
	c.minNumObservations = t.MinNumObservations
	c.bandwidthRampupUpperBoundFactor = t.BwRampupUpperBoundFactor
	c.bandwidthRampupUpperBoundFactorInHold = t.BwRampupUpperBoundInHoldFactor
	c.bandwidthRampupHoldThreshold = t.BwRampupUpperBoundHoldThreshold
	c.boundBestCandidate = t.BoundBestCandidate
	c.useInStartPhase = t.UseInStartPhase
	c.lowerBoundByAckedRateFactor = t.LowerBoundByAckedRateFactor
	c.holdDurationFactor = t.HoldDurationFactor
	c.paddingDuration = t.PaddingDuration
	return &c
}

func (c *lossBasedConfig) valid() bool {
	valid := c.bandwidthRampupUpperBoundFactor > 1.0 &&
		c.bandwidthRampupUpperBoundFactorInHold > 1.0 &&
		c.bandwidthRampupHoldThreshold >= 0.0 &&
		c.rampupAccelerationMaxFactor >= 0.0 &&
		c.rampupAccelerationMaxoutTime > 0
	generatesCandidate := c.appendAcknowledgedRateCandidate || c.appendDelayBasedEstimateCandidate
	for _, f := range c.candidateFactors {
		if f <= 0.0 {
			valid = false
		}
		if f != 1.0 {
			generatesCandidate = true
		}
	}
	return valid && generatesCandidate &&
		c.higherBandwidthBiasFactor >= 0.0 &&
		c.inherentLossLowerBound >= 0.0 && c.inherentLossLowerBound < 1.0 &&
		c.lossThresholdOfHighBandwidthPreference >= 0.0 && c.lossThresholdOfHighBandwidthPreference < 1.0 &&
		c.bandwidthPreferenceSmoothingFactor > 0.0 && c.bandwidthPreferenceSmoothingFactor <= 1.0 &&
		c.inherentLossUpperBoundBandwidthBalance > 0 &&
		c.inherentLossUpperBoundOffset >= c.inherentLossLowerBound && c.inherentLossUpperBoundOffset < 1.0 &&
		c.initialInherentLossEstimate >= 0.0 && c.initialInherentLossEstimate < 1.0 &&
		c.newtonIterations > 0 &&
		c.newtonStepSize > 0.0 &&
		c.observationDurationLowerBound > 0 &&
		c.observationWindowSize >= 2 &&
		c.sendingRateSmoothingFactor >= 0.0 && c.sendingRateSmoothingFactor < 1.0 &&
		c.instantUpperBoundTemporalWeightFactor > 0.0 && c.instantUpperBoundTemporalWeightFactor <= 1.0 &&
		c.instantUpperBoundBandwidthBalance > 0 &&
		c.instantUpperBoundLossOffset >= 0.0 && c.instantUpperBoundLossOffset < 1.0 &&
		c.temporalWeightFactor > 0.0 && c.temporalWeightFactor <= 1.0 &&
		c.bandwidthBackoffLowerBoundFactor <= 1.0 &&
		c.maxIncreaseFactor > 0.0 &&
		c.delayedIncreaseWindow > 0 &&
		c.minNumObservations > 0 &&
		c.lowerBoundByAckedRateFactor >= 0.0
}

type lossBasedResult struct {
	bandwidthEstimate int64
	state             lossBasedState
}

type lossPacketResult struct {
	sequence int64
	size     int64
	sendTime int64
	received bool
}

type channelParameters struct {
	inherentLoss         float64
	lossLimitedBandwidth int64
}

type lossObservation struct {
	numPackets         int
	numLostPackets     int
	numReceivedPackets int
	sendingRate        int64
	size               int64
	lostSize           int64
	id                 int
	// kiloBytes of size, lostSize and size-lostSize, for the solver.
	sizeKB, lostKB, receivedKB float64
}

var negativeZero = math.Copysign(0, -1)

type lossPaddingInfo struct {
	paddingRate      int64
	paddingTimestamp int64
}

type lossHoldInfo struct {
	timestamp int64
	duration  int64
	rate      int64
}

type lossBasedBweV2 struct {
	cfg                               *lossBasedConfig
	acknowledgedBitrate               int64
	hasAcknowledgedBitrate            bool
	currentBestEstimate               channelParameters
	numObservations                   int
	observations                      []lossObservation
	partialPackets                    int
	partialLost                       map[int64]int64
	partialLostMin, partialLostMax    int64 // bounds of partialLost's keys
	partialSize                       int64
	lastSendTimeMostRecentObservation int64
	lastTimeEstimateReduced           int64
	cachedInstantUpperBound           int64
	hasCachedInstantUpperBound        bool
	cachedInstantLowerBound           int64
	hasCachedInstantLowerBound        bool
	instantUpperBoundTemporalWeights  []float64
	temporalWeights                   []float64
	recoveringAfterLossTimestamp      int64
	bandwidthLimitInCurrentWindow     int64
	minBitrate                        int64
	maxBitrate                        int64
	delayBasedEstimate                int64
	result                            lossBasedResult
	lastHoldInfo                      lossHoldInfo
	lastPaddingInfo                   lossPaddingInfo
	averageReportedLossRatio          float64
	bandwidths                        []int64
	candidates                        []channelParameters
	sendingRates                      []int64
}

func newLossBasedBweV2(cfg *lossBasedConfig) *lossBasedBweV2 {
	l := &lossBasedBweV2{
		currentBestEstimate:               channelParameters{lossLimitedBandwidth: minusInfinity},
		partialLost:                       make(map[int64]int64),
		lastSendTimeMostRecentObservation: plusInfinity,
		lastTimeEstimateReduced:           minusInfinity,
		recoveringAfterLossTimestamp:      minusInfinity,
		bandwidthLimitInCurrentWindow:     plusInfinity,
		minBitrate:                        1_000,
		maxBitrate:                        plusInfinity,
		delayBasedEstimate:                plusInfinity,
		result:                            lossBasedResult{state: lossBasedDelayBasedEstimate},
		lastHoldInfo:                      lossHoldInfo{timestamp: minusInfinity, rate: plusInfinity},
		lastPaddingInfo:                   lossPaddingInfo{paddingRate: minusInfinity, paddingTimestamp: minusInfinity},
	}
	if cfg == nil || !cfg.valid() {
		return l
	}
	l.cfg = cfg
	l.currentBestEstimate.inherentLoss = cfg.initialInherentLossEstimate
	l.observations = make([]lossObservation, cfg.observationWindowSize)
	for i := range l.observations {
		l.observations[i].id = -1
		l.observations[i].sendingRate = minusInfinity
	}
	l.temporalWeights = make([]float64, cfg.observationWindowSize)
	l.instantUpperBoundTemporalWeights = make([]float64, cfg.observationWindowSize)
	for i := range cfg.observationWindowSize {
		l.temporalWeights[i] = math.Pow(cfg.temporalWeightFactor, float64(i))
		l.instantUpperBoundTemporalWeights[i] = math.Pow(cfg.instantUpperBoundTemporalWeightFactor, float64(i))
	}
	l.lastHoldInfo.duration = lossBasedInitHoldDuration.Microseconds()
	return l
}

func (l *lossBasedBweV2) enabled() bool {
	return l.cfg != nil
}

func (l *lossBasedBweV2) ready() bool {
	return l.enabled() && isFinite(l.currentBestEstimate.lossLimitedBandwidth) && l.numObservations >= l.cfg.minNumObservations
}

func (l *lossBasedBweV2) readyToUseInStartPhase() bool {
	return l.ready() && l.cfg.useInStartPhase
}

func (l *lossBasedBweV2) lossBasedResult() lossBasedResult {
	if !l.ready() {
		estimate := int64(plusInfinity)
		if isFinite(l.delayBasedEstimate) {
			estimate = l.delayBasedEstimate
		}
		return lossBasedResult{bandwidthEstimate: estimate, state: lossBasedDelayBasedEstimate}
	}
	return l.result
}

func (l *lossBasedBweV2) setAcknowledgedBitrate(rate int64) {
	if isFinite(rate) {
		l.acknowledgedBitrate, l.hasAcknowledgedBitrate = rate, true
		l.calculateInstantLowerBound()
	}
}

func (l *lossBasedBweV2) setBandwidthEstimate(rate int64) {
	if isFinite(rate) {
		l.currentBestEstimate.lossLimitedBandwidth = rate
		l.result = lossBasedResult{bandwidthEstimate: rate, state: lossBasedDelayBasedEstimate}
	}
}

func (l *lossBasedBweV2) setMinMaxBitrate(minimum, maximum int64) {
	if isFinite(minimum) {
		l.minBitrate = minimum
		l.calculateInstantLowerBound()
	}
	if isFinite(maximum) {
		l.maxBitrate = maximum
	}
}

func (l *lossBasedBweV2) updateBandwidthEstimate(packets []lossPacketResult, delayBasedEstimate int64, inALR bool) {
	l.delayBasedEstimate = delayBasedEstimate
	if !l.enabled() || len(packets) == 0 || !l.pushBackObservation(packets) {
		return
	}
	cfg := l.cfg
	if !isFinite(l.currentBestEstimate.lossLimitedBandwidth) {
		if !isFinite(delayBasedEstimate) {
			return
		}
		l.currentBestEstimate.lossLimitedBandwidth = delayBasedEstimate
		l.result = lossBasedResult{bandwidthEstimate: delayBasedEstimate, state: lossBasedDelayBasedEstimate}
	}

	best := l.currentBestEstimate
	objectiveMax := -math.MaxFloat64
	candidates := l.getCandidates(inALR)
	for i, candidate := range candidates {
		// A duplicate candidate cannot beat the earlier one.
		if slices.Contains(candidates[:i], candidate) {
			continue
		}
		l.newtonsMethodUpdate(&candidate)
		objective := l.objective(candidate)
		if objective > objectiveMax || (objective == objectiveMax && candidate.lossLimitedBandwidth > best.lossLimitedBandwidth) {
			objectiveMax = objective
			best = candidate
		}
	}
	if best.lossLimitedBandwidth < l.currentBestEstimate.lossLimitedBandwidth {
		l.lastTimeEstimateReduced = l.lastSendTimeMostRecentObservation
	}

	if l.averageReportedLossRatio > best.inherentLoss && cfg.notIncreaseIfInherentLossLessThanAverageLoss &&
		l.currentBestEstimate.lossLimitedBandwidth < best.lossLimitedBandwidth {
		best.lossLimitedBandwidth = l.currentBestEstimate.lossLimitedBandwidth
	}

	if l.inLossLimitedState() {
		if isFinite(l.recoveringAfterLossTimestamp) &&
			l.recoveringAfterLossTimestamp+cfg.delayedIncreaseWindow.Microseconds() > l.lastSendTimeMostRecentObservation &&
			best.lossLimitedBandwidth > l.bandwidthLimitInCurrentWindow {
			best.lossLimitedBandwidth = l.bandwidthLimitInCurrentWindow
		}
		increasing := l.estimateIncreasingWhenLossLimited(l.currentBestEstimate.lossLimitedBandwidth, best.lossLimitedBandwidth)
		if increasing && l.hasAcknowledgedBitrate {
			rampupFactor := cfg.bandwidthRampupUpperBoundFactor
			if isFinite(l.lastHoldInfo.rate) && l.acknowledgedBitrate < scaled(l.lastHoldInfo.rate, cfg.bandwidthRampupHoldThreshold) {
				rampupFactor = cfg.bandwidthRampupUpperBoundFactorInHold
			}
			best.lossLimitedBandwidth = max(l.currentBestEstimate.lossLimitedBandwidth,
				min(best.lossLimitedBandwidth, scaled(l.acknowledgedBitrate, rampupFactor)))
			if l.result.state == lossBasedDecreasing && best.lossLimitedBandwidth == l.currentBestEstimate.lossLimitedBandwidth {
				best.lossLimitedBandwidth = l.currentBestEstimate.lossLimitedBandwidth + 1
			}
		}
	}

	var bounded int64
	if isFinite(l.delayBasedEstimate) {
		bounded = max(l.instantLowerBound(), min(best.lossLimitedBandwidth, l.instantUpperBound(), l.delayBasedEstimate))
	} else {
		bounded = max(l.instantLowerBound(), min(best.lossLimitedBandwidth, l.instantUpperBound()))
	}
	if cfg.boundBestCandidate && bounded < best.lossLimitedBandwidth {
		l.currentBestEstimate.lossLimitedBandwidth = bounded
		l.currentBestEstimate.inherentLoss = 0
	} else {
		l.currentBestEstimate = best
		if cfg.lowerBoundByAckedRateFactor > 0.0 {
			l.currentBestEstimate.lossLimitedBandwidth = max(l.currentBestEstimate.lossLimitedBandwidth, l.instantLowerBound())
		}
	}

	if l.result.state == lossBasedDecreasing && l.lastHoldInfo.timestamp > l.lastSendTimeMostRecentObservation &&
		bounded < l.delayBasedEstimate {
		if cfg.lowerBoundByAckedRateFactor > 0.0 {
			l.lastHoldInfo.rate = max(l.instantLowerBound(), l.lastHoldInfo.rate)
		}
		l.result.bandwidthEstimate = min(l.lastHoldInfo.rate, bounded)
		return
	}

	paddingDuration := cfg.paddingDuration.Microseconds()
	switch {
	case l.estimateIncreasingWhenLossLimited(l.result.bandwidthEstimate, bounded) && l.canKeepIncreasingState(bounded) &&
		bounded < l.delayBasedEstimate && bounded < l.maxBitrate:
		if paddingDuration > 0 && bounded > l.lastPaddingInfo.paddingRate {
			l.lastPaddingInfo = lossPaddingInfo{paddingRate: bounded, paddingTimestamp: l.lastSendTimeMostRecentObservation}
		}
		l.result.state = lossBasedIncreasing
		if paddingDuration > 0 {
			l.result.state = lossBasedIncreaseUsingPadding
		}
	case bounded < l.delayBasedEstimate && bounded < l.maxBitrate:
		if l.result.state != lossBasedDecreasing && cfg.holdDurationFactor > 0 {
			l.lastHoldInfo = lossHoldInfo{
				timestamp: l.lastSendTimeMostRecentObservation + l.lastHoldInfo.duration,
				duration:  min(lossBasedMaxHoldDuration.Microseconds(), scaled(l.lastHoldInfo.duration, cfg.holdDurationFactor)),
				rate:      bounded,
			}
		}
		l.lastPaddingInfo = lossPaddingInfo{paddingRate: minusInfinity, paddingTimestamp: minusInfinity}
		l.result.state = lossBasedDecreasing
	default:
		l.lastHoldInfo = lossHoldInfo{timestamp: minusInfinity, duration: lossBasedInitHoldDuration.Microseconds(), rate: plusInfinity}
		l.lastPaddingInfo = lossPaddingInfo{paddingRate: minusInfinity, paddingTimestamp: minusInfinity}
		l.result.state = lossBasedDelayBasedEstimate
	}
	l.result.bandwidthEstimate = bounded

	if l.inLossLimitedState() && (!isFinite(l.recoveringAfterLossTimestamp) ||
		l.recoveringAfterLossTimestamp+cfg.delayedIncreaseWindow.Microseconds() < l.lastSendTimeMostRecentObservation) {
		l.bandwidthLimitInCurrentWindow = max(congestionControllerMinBitrate, scaled(l.currentBestEstimate.lossLimitedBandwidth, cfg.maxIncreaseFactor))
		l.recoveringAfterLossTimestamp = l.lastSendTimeMostRecentObservation
	}
}

func (l *lossBasedBweV2) estimateIncreasingWhenLossLimited(oldEstimate, newEstimate int64) bool {
	return (oldEstimate < newEstimate || (oldEstimate == newEstimate &&
		(l.result.state == lossBasedIncreasing || l.result.state == lossBasedIncreaseUsingPadding))) &&
		l.inLossLimitedState()
}

func (l *lossBasedBweV2) updateAverageReportedLossRatio() {
	if l.cfg.useByteLossRate {
		l.averageReportedLossRatio = l.averageReportedByteLossRatio()
	} else {
		l.averageReportedLossRatio = l.averageReportedPacketLossRatio()
	}
}

func (l *lossBasedBweV2) averageReportedPacketLossRatio() float64 {
	if l.numObservations <= 0 {
		return 0
	}
	var packets, lost float64
	for _, o := range l.observations {
		if o.id == -1 {
			continue
		}
		w := l.instantUpperBoundTemporalWeights[(l.numObservations-1)-o.id]
		packets += w * float64(o.numPackets)
		lost += w * float64(o.numLostPackets)
	}
	return lost / packets
}

func (l *lossBasedBweV2) averageReportedByteLossRatio() float64 {
	if l.numObservations <= 0 {
		return 0
	}
	var totalBytes, lostBytes int64
	minLossRate, maxLossRate := 1.0, 0.0
	var minLostBytes, maxLostBytes, minBytesReceived, maxBytesReceived int64
	var sendRateOfMaxLossObservation int64
	for _, o := range l.observations {
		if o.id == -1 {
			continue
		}
		w := l.instantUpperBoundTemporalWeights[(l.numObservations-1)-o.id]
		totalBytes += scaled(o.size, w)
		lostBytes += scaled(o.lostSize, w)
		lossRate := 0.0
		if o.size != 0 {
			lossRate = float64(o.lostSize) / float64(o.size)
		}
		if l.numObservations > 3 {
			if lossRate > maxLossRate {
				maxLossRate = lossRate
				maxLostBytes = scaled(o.lostSize, w)
				maxBytesReceived = scaled(o.size, w)
				sendRateOfMaxLossObservation = o.sendingRate
			}
			if lossRate < minLossRate {
				minLossRate = lossRate
				minLostBytes = scaled(o.lostSize, w)
				minBytesReceived = scaled(o.size, w)
			}
		}
	}
	if scaled(l.medianSendingRate(), l.cfg.medianSendingRateFactor) <= sendRateOfMaxLossObservation {
		return float64(lostBytes) / float64(totalBytes)
	}
	if totalBytes == maxBytesReceived+minBytesReceived {
		return float64(lostBytes) / float64(totalBytes)
	}
	return float64(lostBytes-minLostBytes-maxLostBytes) / float64(totalBytes-maxBytesReceived-minBytesReceived)
}

func (l *lossBasedBweV2) candidateBandwidthUpperBound() int64 {
	upper := l.maxBitrate
	if l.inLossLimitedState() && isFinite(l.bandwidthLimitInCurrentWindow) {
		upper = l.bandwidthLimitInCurrentWindow
	}
	if !l.hasAcknowledgedBitrate {
		return upper
	}
	if l.cfg.rampupAccelerationMaxFactor > 0.0 {
		maxout := l.cfg.rampupAccelerationMaxoutTime.Microseconds()
		sinceReduced := min(maxout, max(0, subUnits(l.lastSendTimeMostRecentObservation, l.lastTimeEstimateReduced)))
		acceleration := float64(scaled(sinceReduced, l.cfg.rampupAccelerationMaxFactor)) / float64(maxout)
		upper = addUnits(upper, scaled(l.acknowledgedBitrate, acceleration))
	}
	return upper
}

func (l *lossBasedBweV2) getCandidates(inALR bool) []channelParameters {
	cfg := l.cfg
	best := l.currentBestEstimate
	bandwidths := l.bandwidths[:0]
	for _, f := range cfg.candidateFactors {
		bandwidths = append(bandwidths, scaled(best.lossLimitedBandwidth, f))
	}
	if l.hasAcknowledgedBitrate && cfg.appendAcknowledgedRateCandidate {
		if !(cfg.notUseAckedRateInALR && inALR) ||
			(cfg.paddingDuration > 0 && addUnits(l.lastPaddingInfo.paddingTimestamp, cfg.paddingDuration.Microseconds()) >= l.lastSendTimeMostRecentObservation) {
			bandwidths = append(bandwidths, scaled(l.acknowledgedBitrate, cfg.bandwidthBackoffLowerBoundFactor))
		}
	}
	if isFinite(l.delayBasedEstimate) && cfg.appendDelayBasedEstimateCandidate && l.delayBasedEstimate > best.lossLimitedBandwidth {
		bandwidths = append(bandwidths, l.delayBasedEstimate)
	}
	if inALR && cfg.appendUpperBoundCandidateInALR && best.lossLimitedBandwidth > l.instantUpperBound() {
		bandwidths = append(bandwidths, l.instantUpperBound())
	}
	l.bandwidths = bandwidths
	upper := l.candidateBandwidthUpperBound()
	candidates := l.candidates[:0]
	for _, bandwidth := range bandwidths {
		candidate := best
		candidate.lossLimitedBandwidth = min(bandwidth, max(best.lossLimitedBandwidth, upper))
		candidate.inherentLoss = l.feasibleInherentLoss(candidate)
		candidates = append(candidates, candidate)
	}
	l.candidates = candidates
	return candidates
}

func lossProbability(inherentLoss float64, lossLimitedBandwidth, sendingRate int64) float64 {
	inherentLoss = min(max(inherentLoss, 0.0), 1.0)
	probability := inherentLoss
	if isFinite(sendingRate) && isFinite(lossLimitedBandwidth) && sendingRate > lossLimitedBandwidth {
		probability += (1 - inherentLoss) * unitRatio(sendingRate-lossLimitedBandwidth, sendingRate)
	}
	return min(max(probability, 1.0e-6), 1.0-1.0e-6)
}

func kiloBytes(bytes int64) float64 {
	return float64(bytes) / 1000.0
}

// derivatives and objective are LossBasedBweV2's GetDerivatives and
// GetObjective. Zero-count terms are skipped, logarithms and squares are reused
// across observations with the same loss probability, and x*x replaces
// math.Pow(x, 2). Results are bit-identical to the direct computation.
func (l *lossBasedBweV2) derivatives(c channelParameters) (first, second float64) {
	byteLoss := l.cfg.useByteLossRate
	lastP, pp, qq := math.NaN(), 0.0, 0.0
	for i := range l.observations {
		o := &l.observations[i]
		if o.id == -1 {
			continue
		}
		p := lossProbability(c.inherentLoss, c.lossLimitedBandwidth, o.sendingRate)
		if p != lastP {
			lastP, pp, qq = p, p*p, (1.0-p)*(1.0-p)
		}
		w := l.temporalWeights[(l.numObservations-1)-o.id]
		lost, received := float64(o.numLostPackets), float64(o.numReceivedPackets)
		if byteLoss {
			lost, received = o.lostKB, o.receivedKB
		}
		lostFirst, lostSecond := 0.0, 0.0
		if lost != 0 {
			lostFirst, lostSecond = lost/p, lost/pp
		}
		first += w * (lostFirst - (received / (1.0 - p)))
		second -= w * (lostSecond + (received / qq))
	}
	if second >= 0.0 {
		second = -1.0e-6
	}
	return first, second
}

func (l *lossBasedBweV2) feasibleInherentLoss(c channelParameters) float64 {
	return min(max(c.inherentLoss, l.cfg.inherentLossLowerBound), l.inherentLossUpperBound(c.lossLimitedBandwidth))
}

func (l *lossBasedBweV2) inherentLossUpperBound(bandwidth int64) float64 {
	if bandwidth == 0 {
		return 1.0
	}
	return min(l.cfg.inherentLossUpperBoundOffset+unitRatio(l.cfg.inherentLossUpperBoundBandwidthBalance, bandwidth), 1.0)
}

func (l *lossBasedBweV2) adjustBiasFactor(lossRate, biasFactor float64) float64 {
	threshold := l.cfg.lossThresholdOfHighBandwidthPreference
	return biasFactor * (threshold - lossRate) / (l.cfg.bandwidthPreferenceSmoothingFactor + math.Abs(threshold-lossRate))
}

func (l *lossBasedBweV2) highBandwidthBias(bandwidth int64) float64 {
	if !isFinite(bandwidth) {
		return 0.0
	}
	kbps := float64(kbpsRounded(bandwidth))
	return l.adjustBiasFactor(l.averageReportedLossRatio, l.cfg.higherBandwidthBiasFactor)*kbps +
		l.adjustBiasFactor(l.averageReportedLossRatio, l.cfg.higherLogBandwidthBiasFactor)*math.Log(1.0+kbps)
}

func (l *lossBasedBweV2) objective(c channelParameters) float64 {
	objective := 0.0
	bias := l.highBandwidthBias(c.lossLimitedBandwidth)
	byteLoss := l.cfg.useByteLossRate
	lastP, logP, logQ := math.NaN(), 0.0, 0.0
	for i := range l.observations {
		o := &l.observations[i]
		if o.id == -1 {
			continue
		}
		p := lossProbability(c.inherentLoss, c.lossLimitedBandwidth, o.sendingRate)
		if p != lastP {
			lastP, logP, logQ = p, math.Log(p), math.Log(1.0-p)
		}
		w := l.temporalWeights[(l.numObservations-1)-o.id]
		lost, received, total := float64(o.numLostPackets), float64(o.numReceivedPackets), float64(o.numPackets)
		if byteLoss {
			lost, received, total = o.lostKB, o.receivedKB, o.sizeKB
		}
		lostTerm := negativeZero // 0 * log(p), as log(p) < 0
		if lost != 0 {
			lostTerm = lost * logP
		}
		objective += w * (lostTerm + (received * logQ))
		objective += w * bias * total
	}
	return objective
}

func (l *lossBasedBweV2) sendingRate(instantaneous int64) int64 {
	if l.numObservations <= 0 {
		return instantaneous
	}
	previous := l.observations[(l.numObservations-1)%l.cfg.observationWindowSize].sendingRate
	return addUnits(scaled(previous, l.cfg.sendingRateSmoothingFactor), scaled(instantaneous, 1.0-l.cfg.sendingRateSmoothingFactor))
}

func (l *lossBasedBweV2) instantUpperBound() int64 {
	if l.hasCachedInstantUpperBound {
		return l.cachedInstantUpperBound
	}
	return l.maxBitrate
}

func (l *lossBasedBweV2) calculateInstantUpperBound() {
	limit := l.maxBitrate
	if l.averageReportedLossRatio > l.cfg.instantUpperBoundLossOffset {
		limit = llround(float64(l.cfg.instantUpperBoundBandwidthBalance) / (l.averageReportedLossRatio - l.cfg.instantUpperBoundLossOffset))
	}
	l.cachedInstantUpperBound, l.hasCachedInstantUpperBound = limit, true
}

func (l *lossBasedBweV2) instantLowerBound() int64 {
	if l.hasCachedInstantLowerBound {
		return l.cachedInstantLowerBound
	}
	return 0
}

func (l *lossBasedBweV2) calculateInstantLowerBound() {
	var lower int64
	if l.hasAcknowledgedBitrate && l.cfg != nil && l.cfg.lowerBoundByAckedRateFactor > 0.0 {
		lower = scaled(l.acknowledgedBitrate, l.cfg.lowerBoundByAckedRateFactor)
	}
	if isFinite(l.minBitrate) {
		lower = max(lower, l.minBitrate)
	}
	l.cachedInstantLowerBound, l.hasCachedInstantLowerBound = lower, true
}

func (l *lossBasedBweV2) newtonsMethodUpdate(c *channelParameters) {
	if l.numObservations <= 0 {
		return
	}
	for range l.cfg.newtonIterations {
		first, second := l.derivatives(*c)
		c.inherentLoss -= l.cfg.newtonStepSize * first / second
		c.inherentLoss = l.feasibleInherentLoss(*c)
	}
}

func (l *lossBasedBweV2) pushBackObservation(packets []lossPacketResult) bool {
	if len(packets) == 0 {
		return false
	}
	l.partialPackets += len(packets)
	lastSendTime, firstSendTime := int64(minusInfinity), int64(plusInfinity)
	for _, p := range packets {
		if p.received {
			// Only a packet reported lost earlier can be in the map.
			if len(l.partialLost) != 0 && p.sequence >= l.partialLostMin && p.sequence <= l.partialLostMax {
				delete(l.partialLost, p.sequence)
			}
		} else if _, ok := l.partialLost[p.sequence]; !ok {
			if len(l.partialLost) == 0 {
				l.partialLostMin, l.partialLostMax = p.sequence, p.sequence
			}
			l.partialLostMin, l.partialLostMax = min(l.partialLostMin, p.sequence), max(l.partialLostMax, p.sequence)
			l.partialLost[p.sequence] = p.size
		}
		l.partialSize += p.size
		lastSendTime = max(lastSendTime, p.sendTime)
		firstSendTime = min(firstSendTime, p.sendTime)
	}
	if !isFinite(l.lastSendTimeMostRecentObservation) {
		l.lastSendTimeMostRecentObservation = firstSendTime
	}
	duration := subUnits(lastSendTime, l.lastSendTimeMostRecentObservation)
	if duration <= 0 || duration < l.cfg.observationDurationLowerBound.Microseconds() {
		return false
	}
	l.lastSendTimeMostRecentObservation = lastSendTime

	o := lossObservation{
		numPackets:     l.partialPackets,
		numLostPackets: len(l.partialLost),
		sendingRate:    l.sendingRate(l.partialSize * 8_000_000 / duration),
		size:           l.partialSize,
	}
	o.numReceivedPackets = o.numPackets - o.numLostPackets
	for _, size := range l.partialLost {
		o.lostSize += size
	}
	o.sizeKB, o.lostKB, o.receivedKB = kiloBytes(o.size), kiloBytes(o.lostSize), kiloBytes(o.size-o.lostSize)
	o.id = l.numObservations
	l.numObservations++
	l.observations[o.id%l.cfg.observationWindowSize] = o

	l.partialPackets, l.partialSize = 0, 0
	clear(l.partialLost)
	l.updateAverageReportedLossRatio()
	l.calculateInstantUpperBound()
	return true
}

func (l *lossBasedBweV2) inLossLimitedState() bool {
	return l.result.state != lossBasedDelayBasedEstimate
}

func (l *lossBasedBweV2) canKeepIncreasingState(estimate int64) bool {
	if l.cfg.paddingDuration == 0 || l.result.state != lossBasedIncreaseUsingPadding {
		return true
	}
	return addUnits(l.lastPaddingInfo.paddingTimestamp, l.cfg.paddingDuration.Microseconds()) >= l.lastSendTimeMostRecentObservation ||
		l.lastPaddingInfo.paddingRate < estimate
}

func (l *lossBasedBweV2) medianSendingRate() int64 {
	rates := l.sendingRates[:0]
	for _, o := range l.observations {
		if o.id == -1 || !isFinite(o.sendingRate) || o.sendingRate == 0 {
			continue
		}
		rates = append(rates, o.sendingRate)
	}
	l.sendingRates = rates
	if len(rates) == 0 {
		return 0
	}
	slices.Sort(rates)
	if len(rates)%2 == 0 {
		return (rates[len(rates)/2-1] + rates[len(rates)/2]) / 2
	}
	return rates[len(rates)/2]
}
