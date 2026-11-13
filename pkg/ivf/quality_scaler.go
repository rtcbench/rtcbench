package ivf

import (
	"math"
	"slices"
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
// 1000 ms maximum buffer, dropping below a 30 % water mark). Each spatial and temporal layer's
// buffer gains its share of the layer's target per frame and pays the frame's bits; in libvpx's
// full-superframe mode a picture is dropped while any layer's buffer is at or below the mark,
// one is encoded after two drops, key pictures never, and a base layer frame that would empty its
// buffer is dropped after encoding. A recording's pictures
// cannot be dropped, so the sender counts the ones libvpx would have dropped for the quality
// scaler and sends them all.
type frameDropper struct {
	p         tuning.FrameDropper
	layers    [][3]rcBuffer
	targets   []float64
	dropCount int
	pictures  int
	started   bool
}

type rcBuffer struct {
	level, target, lastFrame float64
}

const (
	maxConsecutiveDrops = 2
	worstQIndex         = 208
)

func (s temporalShares) top() int {
	for tl := len(s.frames) - 1; tl > 0; tl-- {
		if s.frames[tl] > 0 {
			return tl
		}
	}
	return 0
}

func (d *frameDropper) frameBandwidth(sid, tl int, shares []temporalShares, picture time.Duration) float64 {
	if sid >= len(shares) {
		return 0
	}
	if _, frames := shares[sid].cumulative(tl); frames > 0 {
		return d.layers[sid][tl].target * picture.Seconds() / frames
	}
	return 0
}

func (d *frameDropper) configure(targets []float64, shares []temporalShares, picture time.Duration) {
	for len(d.layers) < len(targets) {
		d.layers = append(d.layers, [3]rcBuffer{})
	}
	if d.started && slices.Equal(targets, d.targets) {
		return
	}
	for sid := range d.layers {
		target := 0.0
		if sid < len(targets) {
			target = targets[sid]
		}
		var layer temporalShares
		if sid < len(shares) {
			layer = shares[sid]
		}
		for tl := range d.layers[sid] {
			b := &d.layers[sid][tl]
			rate, _ := layer.cumulative(tl)
			b.target = target * rate
			if !d.started {
				b.level = d.p.InitialBuffer.Seconds() * b.target
			}
			b.level = min(b.level, d.p.MaxBuffer.Seconds()*b.target)
		}
		top := layer.top()
		if bandwidth, last := d.frameBandwidth(sid, top, shares, picture), d.layers[sid][top].lastFrame; d.started && d.pictures > len(d.layers) && (bandwidth/3 > last/2 || bandwidth < last/2) {
			for tl := range d.layers[sid] {
				d.layers[sid][tl].level = d.p.OptimalBuffer.Seconds() * d.layers[sid][tl].target
			}
		}
	}
	d.targets = append(d.targets[:0], targets...)
	d.started = true
}

func (d *frameDropper) fill(sid, tl int, shares []temporalShares, picture time.Duration) {
	if sid >= len(shares) {
		return
	}
	for i := tl; i <= shares[sid].top(); i++ {
		b := &d.layers[sid][i]
		b.level = min(b.level+d.frameBandwidth(sid, i, shares, picture), d.p.MaxBuffer.Seconds()*b.target)
	}
}

func (d *frameDropper) belowMark(tl int) bool {
	for sid := range d.layers {
		if b := d.layers[sid][tl]; b.target > 0 && b.level <= d.p.DropThresholdPercent/100*d.p.OptimalBuffer.Seconds()*b.target {
			return true
		}
	}
	return false
}

func (d *frameDropper) picture(targets []float64, shares []temporalShares, tid uint8, bits []int, key bool, baseQIndex int, picture time.Duration) bool {
	d.configure(targets, shares, picture)
	d.pictures++
	if len(d.layers) == 0 {
		return false
	}
	tl := min(int(tid), 2)
	frameBits := func(sid int) float64 {
		if sid < len(bits) {
			return float64(bits[sid])
		}
		return 0
	}
	d.fill(0, tl, shares, picture)
	drop := false
	if !key {
		if d.dropCount == maxConsecutiveDrops {
			d.dropCount = 0
		} else if d.p.DropThresholdPercent > 0 {
			drop = d.belowMark(tl)
		}
		if !drop && baseQIndex < worstQIndex {
			drop = d.layers[0][tl].level+d.frameBandwidth(0, tl, shares, picture)-frameBits(0) < 0
		}
	}
	for sid := range d.layers {
		if sid > 0 {
			d.fill(sid, tl, shares, picture)
		}
		d.layers[sid][tl].lastFrame = d.frameBandwidth(sid, tl, shares, picture)
		switch {
		case d.layers[sid][tl].target == 0:
		case drop:
			b := &d.layers[sid][tl]
			b.level = min(b.level, d.p.OptimalBuffer.Seconds()*b.target)
		case sid < len(shares):
			for i := tl; i <= shares[sid].top(); i++ {
				b := &d.layers[sid][i]
				b.level = min(b.level-frameBits(sid), d.p.MaxBuffer.Seconds()*b.target)
			}
		}
	}
	if drop {
		d.dropCount++
	}
	return drop
}

func (d *frameDropper) reset() { *d = frameDropper{p: d.p} }
