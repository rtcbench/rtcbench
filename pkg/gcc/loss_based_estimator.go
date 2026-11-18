package gcc

import (
	"math"
	"time"
)

func (e *BandwidthEstimator) updateLossBased(now time.Time) {
	if !e.lossBased.enabled() || len(e.lossResults) == 0 {
		return
	}
	if e.hasAcked {
		e.lossBased.setAcknowledgedBitrate(int64(e.acked))
	}
	delayBased := int64(plusInfinity)
	if !math.IsInf(e.delayLimit, 1) {
		delayBased = int64(e.delayLimit)
	}
	e.lossBased.updateBandwidthEstimate(e.lossResults, delayBased, e.alr.inALR)
	e.updateEstimate(now)
}

func (e *BandwidthEstimator) PadToTarget() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lossBasedState == lossBasedIncreaseUsingPadding
}

func (p *Padding) PadToTarget() bool {
	if e := p.estimator.Load(); e != nil {
		return e.PadToTarget()
	}
	return false
}
