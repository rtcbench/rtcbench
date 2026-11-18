package gcc

import (
	"errors"
	"math"
	"time"
)

const probeDropThroughputFraction = 0.85

type probing struct {
	enabled          bool
	controller       probeController
	prober           bitrateProber
	estimator        probeBitrateEstimator
	networkAvailable bool
	wake             chan struct{}
	held             int
	release          *probeRelease
	sendFailure      bool
	padded           int
	notified         bool
	lastTarget       float64
	lastLoss         int
	lastRTT          time.Duration
	lastLossState    lossBasedState
	previouslyInALR  bool
	result           float64
	onCluster        func(probeClusterConfig)
	onProbe          func(id int32, at time.Time, bytes, padding int)
	onPacket         func(id int32, at time.Time, size int, padding bool)
}

func (e *BandwidthEstimator) initProbing(start float64, now time.Time) {
	p := &e.probes
	cfg := &e.cfg.BandwidthEstimation.Probing
	p.enabled = cfg.Enabled
	if !p.enabled {
		return
	}
	p.controller = newProbeController(cfg)
	p.prober = newBitrateProber(cfg)
	maximum := e.maximum
	if maximum >= defaultMaxBitrateBps {
		maximum = math.Inf(1)
	}
	e.createProbeClusters(p.controller.setBitrates(e.minimum, start, maximum, now))
	e.notifyProbing(now)
}

func (e *BandwidthEstimator) createProbeClusters(configs []probeClusterConfig) {
	for _, c := range configs {
		if c.rate <= 0 {
			continue
		}
		e.probes.prober.createCluster(c)
		if e.probes.onCluster != nil {
			e.probes.onCluster(c)
		}
	}
}

func (e *BandwidthEstimator) probeCause() bandwidthLimitedCause {
	if e.usage == "overuse" || e.usage == "underuse" {
		return delayBasedLimitedDelayIncreased
	}
	switch e.lossBasedState {
	case lossBasedDecreasing, lossBasedIncreaseUsingPadding:
		return lossLimitedBwe
	case lossBasedIncreasing:
		return lossLimitedBweIncreasing
	}
	return delayBasedLimited
}

func (e *BandwidthEstimator) notifyProbing(now time.Time) {
	p := &e.probes
	if !p.enabled || p.notified && e.target == p.lastTarget && e.lossFraction == p.lastLoss && e.rtt == p.lastRTT && e.lossBasedState == p.lastLossState {
		return
	}
	p.notified, p.lastTarget, p.lastLoss, p.lastRTT, p.lastLossState = true, e.target, e.lossFraction, e.rtt, e.lossBasedState
	e.createProbeClusters(p.controller.setEstimatedBitrate(e.target, e.probeCause(), now))
}

func (e *BandwidthEstimator) processProbing(now time.Time) {
	p := &e.probes
	if !p.enabled {
		return
	}
	p.controller.setALRStartTime(e.alr.started, e.alr.inALR)
	e.createProbeClusters(p.controller.process(now))
	e.notifyProbing(now)
}

func (e *BandwidthEstimator) probeFeedbackStart(now time.Time) {
	p := &e.probes
	if !p.enabled {
		return
	}
	if p.previouslyInALR && !e.alr.inALR {
		p.controller.setALREndedTime(now)
	}
	p.previouslyInALR = e.alr.inALR
}

func (e *BandwidthEstimator) probeResult(results []packetResult) float64 {
	p := &e.probes
	if !p.enabled {
		return 0
	}
	for _, r := range results {
		if r.cluster == 0 {
			continue
		}
		if minProbes, minBytes, ok := p.prober.info(r.cluster); ok {
			p.estimator.handle(r, r.cluster, minProbes, minBytes)
		}
	}
	probe, ok := p.estimator.fetchAndReset()
	if !ok {
		return 0
	}
	if e.hasAcked {
		last := e.delayLimit
		if math.IsInf(last, 1) {
			last = 0
		}
		probe = max(probe, min(last, scaleRate(e.acked, probeDropThroughputFraction)))
	}
	return probe
}

func (e *BandwidthEstimator) probeAfterFeedback(now time.Time, recovered bool) {
	p := &e.probes
	if !p.enabled {
		return
	}
	e.notifyProbing(now)
	if recovered {
		p.controller.setALRStartTime(e.alr.started, e.alr.inALR)
		e.createProbeClusters(p.controller.requestProbe(now))
	}
}

func (e *BandwidthEstimator) SetMaxAllocatedBitrate(bps int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.probes.enabled && bps > 0 {
		e.createProbeClusters(e.probes.controller.onMaxTotalAllocatedBitrate(float64(bps), e.now()))
	}
}

type probeRelease struct {
	ch chan struct{}
	id int32
}

func (e *BandwidthEstimator) probeHold(cluster int32, size int, now time.Time) (int32, time.Time, error) {
	p := &e.probes
	if !p.enabled {
		return 0, now, nil
	}
	if !p.networkAvailable {
		p.networkAvailable = true
		e.createProbeClusters(p.controller.onNetworkAvailability(true, now))
	}
	if cluster != 0 {
		return cluster, now, nil
	}
	p.prober.onIncomingPacket(size)
	if !p.prober.isProbing() {
		return 0, now, nil
	}
	if p.release == nil {
		p.release = &probeRelease{ch: make(chan struct{})}
	}
	release := p.release
	p.held += size
	p.sendFailure = false
	e.wakeProber()
	e.mu.Unlock()
	select {
	case <-release.ch:
	case <-e.done:
	}
	e.mu.Lock()
	if e.closed {
		return 0, now, errors.New("bandwidth estimator closed")
	}
	return release.id, e.now(), nil
}

func (e *BandwidthEstimator) releaseHeld(id int32) int {
	p := &e.probes
	held := p.held
	if p.release != nil {
		p.release.id = id
		close(p.release.ch)
	}
	p.held, p.release = 0, nil
	return held
}

func (e *BandwidthEstimator) alrSent(at time.Time, size int, cluster int32, padding bool) {
	e.alr.onBytesSent(size, at)
	p := &e.probes
	if !p.enabled {
		return
	}
	if cluster != 0 && p.onPacket != nil {
		p.onPacket(cluster, at, size, padding)
	}
}

func (e *BandwidthEstimator) wakeProber() {
	p := &e.probes
	if p.wake == nil {
		p.wake = make(chan struct{}, 1)
		go e.probeLoop(p.wake)
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (e *BandwidthEstimator) probeLoop(wake chan struct{}) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return
		}
		id, recommended, data, first, wait := e.dueProbe(e.now())
		pad := e.pad
		e.mu.Unlock()
		if id != 0 {
			e.sendProbe(pad, id, recommended, data, first)
			continue
		}
		var fire <-chan time.Time
		if wait >= 0 {
			timer.Reset(wait)
			fire = timer.C
		}
		select {
		case <-fire:
		case <-wake:
		case <-e.done:
			return
		}
		timer.Stop()
	}
}

func (e *BandwidthEstimator) dueProbe(now time.Time) (id int32, recommended, data int, first bool, wait time.Duration) {
	p := &e.probes
	next, immediate, ok := p.prober.nextProbeTime()
	if !ok {
		e.releaseHeld(0)
		return 0, 0, 0, false, -1
	}
	if p.sendFailure && p.held == 0 {
		return 0, 0, 0, false, -1
	}
	if !immediate && now.Add(maxEarlyProbeProcessing).Before(next) {
		return 0, 0, 0, false, next.Sub(now)
	}
	c := p.prober.currentCluster(now)
	if c == nil {
		e.releaseHeld(0)
		return 0, 0, 0, false, -1
	}
	return c.id, p.prober.recommendedMinProbeSize(), e.releaseHeld(c.id), c.sentBytes == 0, 0
}

func (e *BandwidthEstimator) sendProbe(pad func(int, int32) int, id int32, recommended, data int, first bool) {
	sent := 0
	if pad != nil {
		if first {
			sent += pad(1, id)
		}
		for data+sent < recommended {
			n := pad(recommended-data-sent, id)
			if n == 0 {
				break
			}
			sent += n
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	p := &e.probes
	p.padded += sent
	data += sent
	p.sendFailure = data == 0
	if p.sendFailure {
		return
	}
	now := e.now()
	if p.onProbe != nil {
		p.onProbe(id, now, data, sent)
	}
	p.prober.probeSent(now, data)
	if !p.prober.isProbing() {
		e.releaseHeld(0)
	}
}
