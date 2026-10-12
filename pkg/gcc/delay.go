package gcc

import "math"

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
}

func newDelayEstimator() delayEstimator {
	return delayEstimator{threshold: 12.5, overTime: -1, usage: "normal"}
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
	burst := arrivalGap >= 0 && arrivalGap <= 5_000 && arrivalGap < sendGap && arrived-g.firstArrival < 100_000
	if sent-g.firstSend > 5_000 && !burst {
		if e.previous.valid {
			sendDelta, recvDelta := g.lastSend-e.previous.lastSend, g.lastArrival-e.previous.lastArrival
			if recvDelta >= 0 && recvDelta < 3_000_000 && sendDelta > 0 {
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
	e.deltas = min(e.deltas+1, 1000)
	e.accumulated += recvDelta - sentDelta
	e.smoothed = .9*e.smoothed + .1*e.accumulated
	e.delayWindow = append(e.delayWindow, delayPoint{float64(arrival) / 1000, e.smoothed})
	if len(e.delayWindow) > 20 {
		e.delayWindow = e.delayWindow[1:]
	}
	trend := e.trend
	if len(e.delayWindow) == 20 {
		var x, y, numerator, denominator float64
		for _, p := range e.delayWindow {
			x += p.at
			y += p.delay
		}
		x /= 20
		y /= 20
		for _, p := range e.delayWindow {
			numerator += (p.at - x) * (p.delay - y)
			denominator += (p.at - x) * (p.at - x)
		}
		if denominator > 0 {
			trend = numerator / denominator
		}
	}
	e.modified = float64(min(e.deltas, 60)) * 4 * trend
	if e.modified > e.threshold {
		if e.overTime < 0 {
			e.overTime = sentDelta / 2
		} else {
			e.overTime += sentDelta
		}
		e.overCount++
		if e.overTime > 10 && e.overCount > 1 && trend >= e.trend {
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
	if e.lastThreshold != 0 && math.Abs(e.modified) <= e.threshold+15 {
		gain := .0087
		if math.Abs(e.modified) < e.threshold {
			gain = .039
		}
		delta := min(max(float64(arrival-e.lastThreshold)/1000, 0), 100)
		e.threshold += gain * (math.Abs(e.modified) - e.threshold) * delta
		e.threshold = min(max(e.threshold, 6), 600)
	}
	e.lastThreshold = arrival
}
