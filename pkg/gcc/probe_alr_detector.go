package gcc

import (
	"math"
	"time"
)

const (
	alrBandwidthUsageRatio = 0.65
	alrStartBudgetLevel    = 0.80
	alrStopBudgetLevel     = 0.50
	alrBudgetWindowMs      = 500
)

type intervalBudget struct {
	targetKbps, maxBytes, remaining int64
}

func (b *intervalBudget) setTargetKbps(kbps int64) {
	b.targetKbps = kbps
	b.maxBytes = alrBudgetWindowMs * kbps / 8
	b.remaining = min(max(-b.maxBytes, b.remaining), b.maxBytes)
}

func (b *intervalBudget) increase(ms int64) {
	b.remaining = min(b.remaining+b.targetKbps*ms/8, b.maxBytes)
}

func (b *intervalBudget) use(bytes int) {
	b.remaining = max(b.remaining-int64(bytes), -b.maxBytes)
}

func (b *intervalBudget) ratio() float64 {
	if b.maxBytes == 0 {
		return 0
	}
	return float64(b.remaining) / float64(b.maxBytes)
}

type alrDetector struct {
	budget   intervalBudget
	lastSend time.Time
	started  time.Time
	inALR    bool
}

func (d *alrDetector) onBytesSent(bytes int, at time.Time) {
	if d.lastSend.IsZero() {
		d.lastSend = at
		return
	}
	delta := at.Sub(d.lastSend)
	d.lastSend = at
	d.budget.use(bytes)
	d.budget.increase((delta.Microseconds() + 500) / 1000)
	if d.budget.ratio() > alrStartBudgetLevel && !d.inALR {
		d.started, d.inALR = at, true
	} else if d.budget.ratio() < alrStopBudgetLevel && d.inALR {
		d.started, d.inALR = time.Time{}, false
	}
}

func (d *alrDetector) setEstimatedBitrate(bps float64) {
	d.budget.setTargetKbps(int64(math.Round(math.Round(bps*alrBandwidthUsageRatio) / 1000)))
}
