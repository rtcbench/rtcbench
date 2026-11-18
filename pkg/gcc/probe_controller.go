package gcc

import (
	"math"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

const (
	maxWaitingTimeForProbingResult = time.Second
	bitrateDropThreshold           = 0.66
	bitrateDropTimeout             = 5 * time.Second
	probeFractionAfterDrop         = 0.85
	alrEndedTimeout                = 3 * time.Second
	minTimeBetweenALRProbes        = 5 * time.Second
	probeUncertainty               = 0.05
	defaultMaxBitrateBps           = 1_000_000_000
)

type bandwidthLimitedCause int

const (
	lossLimitedBweIncreasing bandwidthLimitedCause = iota
	lossLimitedBwe
	delayBasedLimited
	delayBasedLimitedDelayIncreased
	rttBasedBackOffHighRTT
)

type probeClusterConfig struct {
	at            time.Time
	rate          float64
	duration      time.Duration
	minProbeDelta time.Duration
	probes        int
	id            int32
}

type probeControllerState int

const (
	probeInit probeControllerState = iota
	probeWaitingForResult
	probeComplete
)

type probeController struct {
	cfg                    *tuning.Probing
	networkAvailable       bool
	cause                  bandwidthLimitedCause
	state                  probeControllerState
	minToProbeFurther      float64
	lastProbingInitiated   time.Time
	estimate               float64
	start                  float64
	maximum                float64
	lastBweDropProbing     time.Time
	alrStart, alrEnd       time.Time
	inALR, hasALREnd       bool
	periodicALRProbing     bool
	lastLargeDrop          time.Time
	bitrateBeforeLargeDrop float64
	maxTotalAllocated      float64
	nextClusterID          int32
}

func newProbeController(cfg *tuning.Probing) probeController {
	return probeController{
		cfg:                cfg,
		cause:              delayBasedLimited,
		minToProbeFurther:  math.Inf(1),
		maximum:            defaultMaxProbing(cfg),
		periodicALRProbing: cfg.PeriodicALRProbing,
		nextClusterID:      1,
	}
}

func defaultMaxProbing(cfg *tuning.Probing) float64 {
	return float64(cfg.MaxProbingBitrateKbps) * 1000
}

func scaleRate(rate, scale float64) float64 {
	if math.IsInf(rate, 0) {
		return rate
	}
	return math.Round(rate * scale)
}

func (c *probeController) setBitrates(minimum, start, maximum float64, at time.Time) []probeClusterConfig {
	if start > 0 {
		c.start, c.estimate = start, start
	} else if c.start == 0 {
		c.start = minimum
	}
	old := c.maximum
	c.maximum = maximum
	if math.IsInf(maximum, 1) {
		c.maximum = defaultMaxProbing(c.cfg)
	}
	switch c.state {
	case probeInit:
		if c.networkAvailable {
			return c.initiateExponentialProbing(at)
		}
	case probeComplete:
		if c.estimate != 0 && old < c.maximum && c.estimate < c.maximum {
			return c.initiateProbing(at, []float64{c.maximum}, false)
		}
	}
	return nil
}

func (c *probeController) onMaxTotalAllocatedBitrate(maxTotalAllocated float64, at time.Time) []probeClusterConfig {
	if c.cfg.ProbeOnMaxAllocatedBitrateChange && c.state == probeComplete && maxTotalAllocated != c.maxTotalAllocated &&
		c.estimate < c.maximum && c.estimate < maxTotalAllocated && c.inALR {
		c.maxTotalAllocated = maxTotalAllocated
		if c.cfg.FirstAllocationProbeScale <= 0 {
			return nil
		}
		first := scaleRate(maxTotalAllocated, c.cfg.FirstAllocationProbeScale)
		limit := scaleRate(c.estimate, c.cfg.AllocationProbeLimitByCurrentScale)
		limited := limit < first
		if limited {
			first = limit
		}
		probes := []float64{first}
		if !limited && c.cfg.SecondAllocationProbeScale > 0 {
			second := scaleRate(maxTotalAllocated, c.cfg.SecondAllocationProbeScale)
			limited = limit < second
			if limited {
				second = limit
			}
			if second > first {
				probes = append(probes, second)
			}
		}
		return c.initiateProbing(at, probes, limited)
	}
	c.maxTotalAllocated = maxTotalAllocated
	return nil
}

func (c *probeController) onNetworkAvailability(available bool, at time.Time) []probeClusterConfig {
	c.networkAvailable = available
	if !available && c.state == probeWaitingForResult {
		c.state, c.minToProbeFurther = probeComplete, math.Inf(1)
	}
	if available && c.state == probeInit && c.start != 0 {
		return c.initiateExponentialProbing(at)
	}
	return nil
}

func (c *probeController) setState(state probeControllerState) {
	c.state = state
	if state == probeComplete {
		c.minToProbeFurther = math.Inf(1)
	}
}

func (c *probeController) initiateExponentialProbing(at time.Time) []probeClusterConfig {
	probes := []float64{scaleRate(c.start, c.cfg.FirstExponentialProbeScale)}
	if c.cfg.SecondExponentialProbeScale > 0 {
		probes = append(probes, scaleRate(c.start, c.cfg.SecondExponentialProbeScale))
	}
	return c.initiateProbing(at, probes, true)
}

func (c *probeController) setEstimatedBitrate(bitrate float64, cause bandwidthLimitedCause, at time.Time) []probeClusterConfig {
	c.cause = cause
	if bitrate < scaleRate(c.estimate, bitrateDropThreshold) {
		c.lastLargeDrop, c.bitrateBeforeLargeDrop = at, c.estimate
	}
	c.estimate = bitrate
	if c.state == probeWaitingForResult {
		if c.cfg.AbortFurtherProbeIfMaxLowerThanCurrent && (bitrate > c.maximum || c.maxTotalAllocated != 0 && bitrate > 2*c.maxTotalAllocated) {
			c.minToProbeFurther = math.Inf(1)
		}
		if bitrate > c.minToProbeFurther {
			return c.initiateProbing(at, []float64{scaleRate(bitrate, c.cfg.FurtherExponentialProbeScale)}, true)
		}
	}
	return nil
}

func (c *probeController) setALRStartTime(start time.Time, inALR bool) {
	c.alrStart, c.inALR = start, inALR
}

func (c *probeController) setALREndedTime(at time.Time) {
	c.alrEnd, c.hasALREnd = at, true
}

func (c *probeController) requestProbe(at time.Time) []probeClusterConfig {
	alrEndedRecently := c.hasALREnd && at.Sub(c.alrEnd) < alrEndedTimeout
	if (c.inALR || alrEndedRecently) && c.state == probeComplete {
		suggested := scaleRate(c.bitrateBeforeLargeDrop, probeFractionAfterDrop)
		minExpected := scaleRate(suggested, 1-probeUncertainty)
		if minExpected > c.estimate && at.Sub(c.lastLargeDrop) < bitrateDropTimeout && at.Sub(c.lastBweDropProbing) > minTimeBetweenALRProbes {
			c.lastBweDropProbing = at
			return c.initiateProbing(at, []float64{suggested}, false)
		}
	}
	return nil
}

func (c *probeController) timeForALRProbe(at time.Time) bool {
	if c.periodicALRProbing && c.inALR {
		next := c.alrStart
		if c.lastProbingInitiated.After(next) {
			next = c.lastProbingInitiated
		}
		return !at.Before(next.Add(c.cfg.ALRProbingInterval))
	}
	return false
}

func (c *probeController) process(at time.Time) []probeClusterConfig {
	if at.Sub(c.lastProbingInitiated) > maxWaitingTimeForProbingResult && c.state == probeWaitingForResult {
		c.setState(probeComplete)
	}
	if c.estimate == 0 || c.state != probeComplete {
		return nil
	}
	if c.timeForALRProbe(at) {
		return c.initiateProbing(at, []float64{scaleRate(c.estimate, c.cfg.ALRProbeScale)}, true)
	}
	return nil
}

func (c *probeController) createProbeClusterConfig(at time.Time, rate float64) probeClusterConfig {
	config := probeClusterConfig{
		at:            at,
		rate:          rate,
		duration:      c.cfg.MinProbeDuration,
		minProbeDelta: c.cfg.MinProbeDelta,
		probes:        c.cfg.MinProbePacketsSent,
		id:            c.nextClusterID,
	}
	c.nextClusterID++
	return config
}

func (c *probeController) initiateProbing(now time.Time, rates []float64, probeFurther bool) []probeClusterConfig {
	if c.cfg.SkipIfEstimateLargerThanFractionOfMax > 0 {
		maxProbeRate := c.maximum
		if c.maxTotalAllocated != 0 {
			maxProbeRate = min(scaleRate(c.maxTotalAllocated, c.cfg.SkipProbeMaxAllocatedScale), c.maximum)
		}
		if c.estimate > scaleRate(maxProbeRate, c.cfg.SkipIfEstimateLargerThanFractionOfMax) {
			c.setState(probeComplete)
			return nil
		}
	}
	maxProbe := c.maximum
	if c.maxTotalAllocated > 0 {
		maxProbe = min(maxProbe, 2*c.maxTotalAllocated)
	}
	switch c.cause {
	case rttBasedBackOffHighRTT, delayBasedLimitedDelayIncreased, lossLimitedBwe:
		return nil
	case lossLimitedBweIncreasing:
		maxProbe = min(maxProbe, scaleRate(c.estimate, c.cfg.LossLimitedProbeScale))
	}
	configs := make([]probeClusterConfig, 0, len(rates))
	for _, rate := range rates {
		if rate >= maxProbe {
			rate, probeFurther = maxProbe, false
		}
		configs = append(configs, c.createProbeClusterConfig(now, rate))
	}
	c.lastProbingInitiated = now
	if probeFurther {
		c.state = probeWaitingForResult
		c.minToProbeFurther = scaleRate(configs[len(configs)-1].rate, c.cfg.FurtherProbeThreshold)
	} else {
		c.setState(probeComplete)
	}
	return configs
}
