package ivf

import (
	"math"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

// Chromium quality_scaler.cc and quality_scaling_experiment.cc use these VP9
// thresholds. Layer frames in one picture share a timestamp, so only the first
// advances the time-weighted averages.
type qualityScaler struct {
	p          tuning.QualityScaler
	high, low  expFilter
	drops      movingAverage
	frames     int
	scaledDown bool
	nextCheck  time.Time
	lastSample time.Time
}

// expFilter is rtc::ExpFilter: the decay is raised to the time between samples.
type expFilter struct {
	decay, value float64
	set          bool
}

func (f *expFilter) apply(dt time.Duration, sample float64) {
	if !f.set {
		f.value, f.set = sample, true
		return
	}
	a := math.Pow(f.decay, float64(dt.Milliseconds()))
	f.value = a*f.value + (1-a)*sample
}

// movingAverage is rtc::MovingAverage over the last 150 samples.
type movingAverage struct {
	samples []int
	sum     int
}

func (m *movingAverage) add(v int) {
	m.samples = append(m.samples, v)
	m.sum += v
	if len(m.samples) > 150 {
		m.sum -= m.samples[0]
		m.samples = m.samples[1:]
	}
}

func (m *movingAverage) average() int {
	if len(m.samples) == 0 {
		return 0
	}
	return m.sum / len(m.samples)
}

func newQualityScaler(now time.Time, p tuning.QualityScaler) *qualityScaler {
	return &qualityScaler{p: p, high: expFilter{decay: p.FastAlpha}, low: expFilter{decay: p.SlowAlpha}, nextCheck: now.Add(p.CheckPeriod)}
}

func (q *qualityScaler) report(now time.Time, qp int) {
	var dt time.Duration
	if !q.lastSample.IsZero() {
		dt = now.Sub(q.lastSample)
	}
	q.lastSample = now
	q.high.apply(dt, float64(qp))
	q.low.apply(dt, float64(qp))
	q.drops.add(0)
	q.frames++
}

func (q *qualityScaler) dropped() {
	q.drops.add(100)
	q.frames++
}

// check returns +1 to raise the resolution, -1 to lower it, else 0.
func (q *qualityScaler) check(now time.Time) int {
	if now.Before(q.nextCheck) {
		return 0
	}
	decision := 0
	enough := q.frames >= q.p.MinFrames
	if enough {
		switch {
		case q.drops.average() >= q.p.DropPercent, q.high.set && int(q.high.value) > q.p.HighQP:
			decision = -1
		case q.low.set && int(q.low.value) <= q.p.LowQP:
			decision = 1
		}
	}
	if decision != 0 {
		q.high, q.low = expFilter{decay: q.high.decay}, expFilter{decay: q.low.decay}
		q.drops, q.frames, q.lastSample = movingAverage{}, 0, time.Time{}
		if decision < 0 {
			q.scaledDown = true
		}
	}
	period := q.p.CheckPeriod
	switch {
	case !q.scaledDown:
	case !enough:
		period /= 2
	default:
		period = time.Duration(float64(period) * q.p.SlowerCheckFactor)
	}
	q.nextCheck = now.Add(period)
	return decision
}

// frameDropper is libvpx's VP9 frame dropping (vp9_ratectrl.c vp9_rc_drop_frame) with
// Chromium's encoder settings (libvpx_vp9_encoder.cc: a 500 ms initial, 600 ms optimal and
// 1000 ms maximum buffer, dropping below a 30 % water mark). The buffer gains a frame's
// share of the target per picture and pays the picture's bits; every picture is dropped while
// the buffer is empty and every other one while it is below the mark. A recording's pictures
// cannot be dropped, so the sender counts the ones libvpx would have dropped for the quality
// scaler and sends them all.
type frameDropper struct {
	p                 tuning.FrameDropper
	bitsOff           float64
	decimation, count int
	started           bool
}

func (d *frameDropper) picture(targetBps float64, bits int, dur time.Duration) bool {
	if !d.started {
		d.bitsOff, d.started = d.p.InitialBuffer.Seconds()*targetBps, true
	}
	drop := d.bitsOff < 0
	if !drop {
		mark := d.p.DropThresholdPercent / 100 * d.p.OptimalBuffer.Seconds() * targetBps
		if d.bitsOff > mark && d.decimation > 0 {
			d.decimation--
		} else if d.bitsOff <= mark && d.decimation == 0 {
			d.decimation = 1
		}
		if d.decimation > 0 {
			if d.count > 0 {
				d.count--
				drop = true
			} else {
				d.count = d.decimation
			}
		} else {
			d.count = 0
		}
	}
	d.bitsOff += targetBps * dur.Seconds()
	if !drop {
		d.bitsOff -= float64(bits)
	}
	d.bitsOff = min(d.bitsOff, d.p.MaxBuffer.Seconds()*targetBps)
	return drop
}

func (d *frameDropper) reset() { *d = frameDropper{p: d.p} }
