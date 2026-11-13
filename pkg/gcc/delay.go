package gcc

import (
	"math"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

type arrivalGroup struct {
	firstSend, lastSend, firstArrival, lastArrival int64
	valid                                          bool
}

type delayPoint struct{ at, delay float64 }

type delayEstimator struct {
	current, previous                                 arrivalGroup
	delayWindow                                       []delayPoint
	accumulated, smoothed, trend, modified, threshold float64
	deltas, overCount                                 int
	overTime                                          float64
	lastThreshold                                     int64
	usage                                             string
	trendline                                         tuning.Trendline
	groupUS, burstUS, maxBurstUS, maxDeltaUS          int64
	overusingMs                                       float64
}

func newDelayEstimator(t tuning.BandwidthEstimation) delayEstimator {
	return delayEstimator{
		threshold:   t.Trendline.InitialThresholdMs,
		overTime:    -1,
		usage:       "normal",
		trendline:   t.Trendline,
		groupUS:     t.InterArrival.SendTimeGroupLength.Microseconds(),
		burstUS:     t.InterArrival.BurstDeltaThreshold.Microseconds(),
		maxBurstUS:  t.InterArrival.MaxBurstDuration.Microseconds(),
		maxDeltaUS:  t.InterArrival.ArrivalTimeOffsetThreshold.Microseconds(),
		overusingMs: float64(t.Trendline.OverusingTimeThreshold) / float64(time.Millisecond),
	}
}

func (e *delayEstimator) addArrival(sent, arrived int64) {
	g := &e.current
	if !g.valid {
		*g = arrivalGroup{sent, sent, arrived, arrived, true}
		return
	}
	if sent < g.firstSend {
		return
	}
	arrivalGap, sendGap := arrived-g.lastArrival, sent-g.lastSend
	burst := arrivalGap >= 0 && arrivalGap <= e.burstUS && arrivalGap < sendGap && arrived-g.firstArrival < e.maxBurstUS
	if sent-g.firstSend > e.groupUS && !burst {
		if e.previous.valid {
			sendDelta, recvDelta := g.lastSend-e.previous.lastSend, g.lastArrival-e.previous.lastArrival
			if recvDelta >= 0 && recvDelta < e.maxDeltaUS && sendDelta > 0 {
				e.addDelay(float64(sendDelta)/1000, float64(recvDelta)/1000, g.lastArrival)
			}
		}
		e.previous = *g
		*g = arrivalGroup{sent, sent, arrived, arrived, true}
	} else {
		g.lastSend = max(g.lastSend, sent)
		g.lastArrival = max(g.lastArrival, arrived)
	}
}

func (e *delayEstimator) addDelay(sentDelta, recvDelta float64, arrival int64) {
	tl := &e.trendline
	e.deltas = min(e.deltas+1, 1000)
	e.accumulated += recvDelta - sentDelta
	e.smoothed = tl.SmoothingCoefficient*e.smoothed + (1-tl.SmoothingCoefficient)*e.accumulated
	e.delayWindow = append(e.delayWindow, delayPoint{float64(arrival) / 1000, e.smoothed})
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
		if denominator > 0 {
			trend = numerator / denominator
		}
	}
	e.modified = float64(min(e.deltas, tl.MinNumDeltas)) * tl.ThresholdGain * trend
	if e.modified > e.threshold {
		if e.overTime < 0 {
			e.overTime = sentDelta / 2
		} else {
			e.overTime += sentDelta
		}
		e.overCount++
		if e.overTime > e.overusingMs && e.overCount > 1 && trend >= e.trend {
			e.usage = "overuse"
			e.overTime = 0
			e.overCount = 0
		}
	} else {
		e.overTime, e.overCount = -1, 0
		e.usage = "normal"
		if e.modified < -e.threshold {
			e.usage = "underuse"
		}
	}
	e.trend = trend
	if e.lastThreshold != 0 && math.Abs(e.modified) <= e.threshold+tl.MaxAdaptOffsetMs {
		gain := tl.ThresholdUpGain
		if math.Abs(e.modified) < e.threshold {
			gain = tl.ThresholdDownGain
		}
		delta := min(max(float64(arrival-e.lastThreshold)/1000, 0), 100)
		e.threshold += gain * (math.Abs(e.modified) - e.threshold) * delta
		e.threshold = min(max(e.threshold, tl.MinThresholdMs), tl.MaxThresholdMs)
	}
	e.lastThreshold = arrival
}
