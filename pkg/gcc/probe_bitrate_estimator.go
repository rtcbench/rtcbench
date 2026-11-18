package gcc

import "math"

const (
	minReceivedProbesRatio   = 0.8
	minReceivedBytesRatio    = 0.8
	maxValidProbeRatio       = 2.0
	minRatioUnsaturatedLink  = 0.9
	targetUtilizationProbe   = 0.95
	maxProbeClusterHistoryUS = 1_000_000
	maxProbeIntervalUS       = 1_000_000
)

type aggregatedProbeCluster struct {
	id                                     int32
	probes                                 int
	firstSend, lastSend                    int64
	firstReceive, lastReceive              int64
	sizeLastSend, sizeFirstReceive, totalB int
}

type probeBitrateEstimator struct {
	clusters []aggregatedProbeCluster
	estimate float64
	has      bool
}

func (p *probeBitrateEstimator) eraseOld(receive int64) {
	kept := p.clusters[:0]
	for _, c := range p.clusters {
		if c.lastReceive+maxProbeClusterHistoryUS >= receive {
			kept = append(kept, c)
		}
	}
	p.clusters = kept
}

func (p *probeBitrateEstimator) cluster(id int32) *aggregatedProbeCluster {
	for i := range p.clusters {
		if p.clusters[i].id == id {
			return &p.clusters[i]
		}
	}
	p.clusters = append(p.clusters, aggregatedProbeCluster{
		id:           id,
		firstSend:    math.MaxInt64,
		lastSend:     math.MinInt64,
		firstReceive: math.MaxInt64,
		lastReceive:  math.MinInt64,
	})
	return &p.clusters[len(p.clusters)-1]
}

func (p *probeBitrateEstimator) handle(r packetResult, cluster int32, minProbes, minBytes int) (float64, bool) {
	p.eraseOld(r.recv)
	c := p.cluster(cluster)
	if r.sent < c.firstSend {
		c.firstSend = r.sent
	}
	if r.sent > c.lastSend {
		c.lastSend, c.sizeLastSend = r.sent, r.size
	}
	if r.recv < c.firstReceive {
		c.firstReceive, c.sizeFirstReceive = r.recv, r.size
	}
	if r.recv > c.lastReceive {
		c.lastReceive = r.recv
	}
	c.totalB += r.size
	c.probes++
	if c.probes < int(float64(minProbes)*minReceivedProbesRatio) || c.totalB < int(math.Round(float64(minBytes)*minReceivedBytesRatio)) {
		return 0, false
	}
	sendInterval, receiveInterval := c.lastSend-c.firstSend, c.lastReceive-c.firstReceive
	if sendInterval <= 0 || sendInterval > maxProbeIntervalUS || receiveInterval <= 0 || receiveInterval > maxProbeIntervalUS {
		return 0, false
	}
	sendRate := float64(int64(c.totalB-c.sizeLastSend) * 8_000_000 / sendInterval)
	receiveRate := float64(int64(c.totalB-c.sizeFirstReceive) * 8_000_000 / receiveInterval)
	if receiveRate/sendRate > maxValidProbeRatio {
		return 0, false
	}
	result := min(sendRate, receiveRate)
	if receiveRate < scaleRate(sendRate, minRatioUnsaturatedLink) {
		result = scaleRate(receiveRate, targetUtilizationProbe)
	}
	p.estimate, p.has = result, true
	return result, true
}

func (p *probeBitrateEstimator) fetchAndReset() (float64, bool) {
	estimate, has := p.estimate, p.has
	p.estimate, p.has = 0, false
	return estimate, has
}
