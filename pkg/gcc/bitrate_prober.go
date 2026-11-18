package gcc

import (
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

const (
	probeClusterTimeout     = 5 * time.Second
	maxPendingProbeClusters = 5
	recentProbeClusters     = 16
	maxEarlyProbeProcessing = time.Millisecond
)

type proberState int

const (
	proberInactive proberState = iota
	proberActive
)

type probeCluster struct {
	id                   int32
	minProbes, minBytes  int
	rate                 float64
	minProbeDelta        time.Duration
	requestedAt, started time.Time
	sentProbes           int
	sentBytes            int
}

type probeClusterInfo struct {
	id                  int32
	minProbes, minBytes int
}

type bitrateProber struct {
	state          proberState
	clusters       []probeCluster
	next           time.Time
	hasNext        bool
	maxProbeDelay  time.Duration
	minPacketSize  int
	recent         [recentProbeClusters]probeClusterInfo
	recentAssigned int
}

func newBitrateProber(cfg *tuning.Probing) bitrateProber {
	return bitrateProber{state: proberInactive, maxProbeDelay: cfg.MaxProbeDelay, minPacketSize: cfg.MinPacketSizeBytes}
}

func rateBytes(rate float64, d time.Duration) int {
	return int((int64(rate)*d.Microseconds() + 4_000_000) / 8_000_000)
}

func (p *bitrateProber) isProbing() bool { return p.state == proberActive }

func (p *bitrateProber) pop() {
	p.clusters = p.clusters[:copy(p.clusters, p.clusters[1:])]
}

func (p *bitrateProber) createCluster(c probeClusterConfig) {
	for len(p.clusters) > 0 && (c.at.Sub(p.clusters[0].requestedAt) > probeClusterTimeout || len(p.clusters) > maxPendingProbeClusters) {
		p.pop()
	}
	cluster := probeCluster{
		id:            c.id,
		minProbes:     c.probes,
		minBytes:      rateBytes(c.rate, c.duration),
		rate:          c.rate,
		minProbeDelta: c.minProbeDelta,
		requestedAt:   c.at,
	}
	p.clusters = append(p.clusters, cluster)
	p.recent[p.recentAssigned%recentProbeClusters] = probeClusterInfo{cluster.id, cluster.minProbes, cluster.minBytes}
	p.recentAssigned++
	p.maybeSetActive(0)
}

func (p *bitrateProber) info(id int32) (minProbes, minBytes int, ok bool) {
	for _, info := range p.recent {
		if info.id == id {
			return info.minProbes, info.minBytes, true
		}
	}
	return 0, 0, false
}

func (p *bitrateProber) maybeSetActive(packetSize int) {
	if len(p.clusters) > 0 && p.state == proberInactive && packetSize >= min(p.recommendedMinProbeSize(), p.minPacketSize) {
		p.hasNext, p.state = false, proberActive
	}
}

func (p *bitrateProber) onIncomingPacket(packetSize int) { p.maybeSetActive(packetSize) }

func (p *bitrateProber) nextProbeTime() (at time.Time, immediate, ok bool) {
	if p.state != proberActive || len(p.clusters) == 0 {
		return time.Time{}, false, false
	}
	return p.next, !p.hasNext, true
}

func (p *bitrateProber) currentCluster(now time.Time) *probeCluster {
	if len(p.clusters) == 0 || p.state != proberActive {
		return nil
	}
	if p.hasNext && now.Sub(p.next) > p.maxProbeDelay {
		p.pop()
		if len(p.clusters) == 0 {
			p.state = proberInactive
			return nil
		}
	}
	return &p.clusters[0]
}

func (p *bitrateProber) recommendedMinProbeSize() int {
	if len(p.clusters) == 0 {
		return 0
	}
	return rateBytes(p.clusters[0].rate, p.clusters[0].minProbeDelta)
}

func (p *bitrateProber) probeSent(now time.Time, size int) {
	if len(p.clusters) == 0 {
		return
	}
	c := &p.clusters[0]
	if c.sentProbes == 0 {
		c.started = now
	}
	c.sentBytes += size
	c.sentProbes++
	p.next = c.started.Add(time.Duration(int64(c.sentBytes)*8_000_000/int64(c.rate)) * time.Microsecond)
	p.hasNext = true
	if c.sentBytes >= c.minBytes && c.sentProbes >= c.minProbes {
		p.pop()
	}
	if len(p.clusters) == 0 {
		p.state = proberInactive
	}
}
