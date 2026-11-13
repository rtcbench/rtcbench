package gcc

import (
	"math"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

const maxThresholdTimeDeltaMs = 100

type arrivalGroup struct {
	firstSend, send, firstArrival, complete, system int64
	valid                                           bool
}

type delayPoint struct{ at, delay float64 }

type delayEstimator struct {
	current, previous                                 arrivalGroup
	reordered, reorderLimit                           int
	delayWindow                                       []delayPoint
	accumulated, smoothed, trend, modified, threshold float64
	deltas, overCount                                 int
	overTime                                          float64
	firstArrival, lastThreshold                       int64
	hasFirstArrival, hasThreshold                     bool
	usage                                             string
	trendline                                         tuning.Trendline
	groupUS, burstUS, maxBurstUS, maxOffsetUS         int64
	overusingMs                                       float64
}

func newDelayEstimator(t tuning.BandwidthEstimation) delayEstimator {
	return delayEstimator{
		threshold:    t.Trendline.InitialThresholdMs,
		overTime:     -1,
		usage:        "normal",
		trendline:    t.Trendline,
		groupUS:      t.InterArrival.SendTimeGroupLength.Microseconds(),
		burstUS:      t.InterArrival.BurstDeltaThreshold.Microseconds(),
		maxBurstUS:   t.InterArrival.MaxBurstDuration.Microseconds(),
		maxOffsetUS:  t.InterArrival.ArrivalTimeOffsetThreshold.Microseconds(),
		reorderLimit: t.InterArrival.ReorderedResetThreshold,
		overusingMs:  float64(t.Trendline.OverusingTimeThreshold) / float64(time.Millisecond),
	}
}

func (e *delayEstimator) addArrival(sent, arrived, system int64) {
	g := &e.current
	if !g.valid {
		*g = arrivalGroup{firstSend: sent, send: sent, firstArrival: arrived, complete: arrived, system: system, valid: true}
		return
	}
	if sent < g.firstSend {
		return
	}
	if e.newGroup(sent, arrived) {
		if e.previous.valid {
			sendDelta, recvDelta := g.send-e.previous.send, g.complete-e.previous.complete
			if recvDelta-(g.system-e.previous.system) >= e.maxOffsetUS {
				e.resetGroups()
				return
			}
			if recvDelta < 0 {
				if e.reordered++; e.reordered >= e.reorderLimit {
					e.resetGroups()
				}
				return
			}
			e.reordered = 0
			e.addDelay(float64(sendDelta)/1000, float64(recvDelta)/1000, arrived)
		}
		e.previous = *g
		*g = arrivalGroup{firstSend: sent, send: sent, firstArrival: arrived, valid: true}
	} else {
		g.send = max(g.send, sent)
	}
	g.complete, g.system = arrived, system
}

func (e *delayEstimator) newGroup(sent, arrived int64) bool {
	g := &e.current
	arrivalDelta, sendDelta := arrived-g.complete, sent-g.send
	if sendDelta == 0 {
		return false
	}
	if arrivalDelta-sendDelta < 0 && arrivalDelta <= e.burstUS && arrived-g.firstArrival < e.maxBurstUS {
		return false
	}
	return sent-g.firstSend > e.groupUS
}

func (e *delayEstimator) resetGroups() {
	e.current, e.previous, e.reordered = arrivalGroup{}, arrivalGroup{}, 0
}

func (e *delayEstimator) addDelay(sentDelta, recvDelta float64, arrival int64) {
	tl := &e.trendline
	arrivalMs := arrival / 1000
	e.deltas = min(e.deltas+1, 1000)
	if !e.hasFirstArrival {
		e.firstArrival, e.hasFirstArrival = arrivalMs, true
	}
	e.accumulated += recvDelta - sentDelta
	e.smoothed = tl.SmoothingCoefficient*e.smoothed + (1-tl.SmoothingCoefficient)*e.accumulated
	e.delayWindow = append(e.delayWindow, delayPoint{float64(arrivalMs - e.firstArrival), e.smoothed})
	if len(e.delayWindow) > tl.WindowSize {
		e.delayWindow = e.delayWindow[1:]
	}
	trend := e.trend
	if len(e.delayWindow) == tl.WindowSize {
		var x, y, numerator, denominator float64
		for _, p := range e.delayWindow {
			x += p.at
			y += p.delay
		}
		x /= float64(tl.WindowSize)
		y /= float64(tl.WindowSize)
		for _, p := range e.delayWindow {
			numerator += (p.at - x) * (p.delay - y)
			denominator += (p.at - x) * (p.at - x)
		}
		if denominator != 0 {
			trend = numerator / denominator
		}
	}
	e.detect(trend, sentDelta, arrivalMs)
}

func (e *delayEstimator) detect(trend, sentDelta float64, nowMs int64) {
	tl := &e.trendline
	if e.deltas < 2 {
		e.usage = "normal"
		return
	}
	e.modified = float64(min(e.deltas, tl.MinNumDeltas)) * trend * tl.ThresholdGain
	if e.modified > e.threshold {
		if e.overTime == -1 {
			e.overTime = sentDelta / 2
		} else {
			e.overTime += sentDelta
		}
		e.overCount++
		if e.overTime > e.overusingMs && e.overCount > 1 && trend >= e.trend {
			e.overTime, e.overCount, e.usage = 0, 0, "overuse"
		}
	} else if e.modified < -e.threshold {
		e.overTime, e.overCount, e.usage = -1, 0, "underuse"
	} else {
		e.overTime, e.overCount, e.usage = -1, 0, "normal"
	}
	e.trend = trend
	if !e.hasThreshold {
		e.lastThreshold, e.hasThreshold = nowMs, true
	}
	if math.Abs(e.modified) > e.threshold+tl.MaxAdaptOffsetMs {
		e.lastThreshold = nowMs
		return
	}
	gain := tl.ThresholdUpGain
	if math.Abs(e.modified) < e.threshold {
		gain = tl.ThresholdDownGain
	}
	delta := min(nowMs-e.lastThreshold, maxThresholdTimeDeltaMs)
	e.threshold += gain * (math.Abs(e.modified) - e.threshold) * float64(delta)
	e.threshold = min(max(e.threshold, tl.MinThresholdMs), tl.MaxThresholdMs)
	e.lastThreshold = nowMs
}

type linkCapacity struct {
	estimate, deviation float64
	valid               bool
}

func (c *linkCapacity) spread(a *tuning.AIMD) float64 {
	return a.CapacityDeviations * math.Sqrt(c.deviation*c.estimate)
}

func (c *linkCapacity) upper(a *tuning.AIMD) float64 {
	if !c.valid {
		return math.Inf(1)
	}
	return (c.estimate + c.spread(a)) * 1000
}

func (c *linkCapacity) lower(a *tuning.AIMD) float64 {
	if !c.valid {
		return 0
	}
	return max(0, c.estimate-c.spread(a)) * 1000
}

func (c *linkCapacity) update(sampleBps float64, a *tuning.AIMD) {
	sample := math.Floor(sampleBps/1000 + .5)
	alpha := a.CapacitySampleWeight
	if !c.valid {
		c.estimate, c.valid = sample, true
	} else {
		c.estimate = (1-alpha)*c.estimate + alpha*sample
	}
	err := c.estimate - sample
	c.deviation = (1-alpha)*c.deviation + alpha*err*err/max(c.estimate, 1)
	c.deviation = min(max(c.deviation, a.CapacityMinDeviation), a.CapacityMaxDeviation)
}

type aimdRateControl struct {
	cfg              *tuning.AIMD
	rate, minimum    float64
	latestThroughput float64
	state            string
	lastChange       time.Time
	capacity         linkCapacity
	rtt              time.Duration
}

func newAIMDRateControl(cfg *tuning.AIMD, start, minimum float64, rtt time.Duration) aimdRateControl {
	return aimdRateControl{
		cfg:              cfg,
		rate:             start,
		minimum:          minimum,
		latestThroughput: start,
		state:            "hold",
		capacity:         linkCapacity{deviation: cfg.CapacityMinDeviation},
		rtt:              rtt,
	}
}

func (a *aimdRateControl) timeToReduceFurther(at time.Time, throughput float64) bool {
	interval := min(max(a.rtt, a.cfg.MinReductionInterval), a.cfg.MaxReductionInterval)
	if a.lastChange.IsZero() || at.Sub(a.lastChange) >= interval {
		return true
	}
	return throughput < .5*a.rate
}

func (a *aimdRateControl) setEstimate(rate float64, at time.Time) {
	a.rate = max(rate, a.minimum)
	a.lastChange = at
}

func (a *aimdRateControl) nearMaxIncreasePerSecond() float64 {
	bitsPerFrame := a.rate / a.cfg.NearCapacityFrameRate
	packetBits := bitsPerFrame / math.Ceil(bitsPerFrame/float64(a.cfg.NearCapacityPacketBytes*8))
	return max(a.cfg.MinNearCapacityIncreaseKbps*1000, packetBits/(2*(a.rtt+a.cfg.ResponseTimeOffset).Seconds()))
}

func (a *aimdRateControl) update(usage string, acked float64, hasAcked bool, at time.Time, holdIncrease, staleCapacity bool) {
	c := a.cfg
	throughput := a.latestThroughput
	if hasAcked {
		throughput, a.latestThroughput = acked, acked
	}
	switch usage {
	case "normal":
		if a.state == "hold" {
			a.lastChange, a.state = at, "increase"
		}
	case "overuse":
		a.state = "decrease"
	case "underuse":
		a.state = "hold"
	}
	next := a.rate
	switch a.state {
	case "increase":
		if throughput > a.capacity.upper(c) || staleCapacity {
			a.capacity.valid = false
		}
		limit := c.ThroughputLimitFactor*throughput + c.ThroughputLimitOffsetKbps*1000
		if holdIncrease {
			limit = a.rate
		}
		if a.rate < limit {
			var increased float64
			if a.capacity.valid && (c.NearCapacityRatio == 0 || a.rate > c.NearCapacityRatio*a.capacity.estimate*1000) {
				increased = a.rate + a.nearMaxIncreasePerSecond()*at.Sub(a.lastChange).Seconds()
			} else {
				alpha := c.IncreasePerSecond
				if !a.lastChange.IsZero() {
					alpha = math.Pow(alpha, min(at.Sub(a.lastChange).Seconds(), 1))
				}
				increased = a.rate + max(a.rate*(alpha-1), c.MinIncreaseKbps*1000)
			}
			next = min(increased, limit)
		}
		a.lastChange = at
	case "decrease":
		decreased := throughput * c.Beta
		if decreased > c.DecreaseOffsetKbps*1000 {
			decreased -= c.DecreaseOffsetKbps * 1000
		}
		if decreased > a.rate && a.capacity.valid {
			decreased = c.Beta * a.capacity.estimate * 1000
		}
		if decreased < a.rate {
			next = decreased
		}
		if throughput < a.capacity.lower(c) {
			a.capacity.valid = false
		}
		a.capacity.update(throughput, c)
		a.state, a.lastChange = "hold", at
	}
	a.rate = max(next, a.minimum)
}
