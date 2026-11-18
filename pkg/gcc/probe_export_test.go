package gcc

import "time"

type ProbeCluster struct {
	ID       int32
	At       time.Time
	RateBps  float64
	MinBytes int
}

type ProbeTick struct {
	ID             int32
	At             time.Time
	Bytes, Padding int
}

type ProbePacket struct {
	ID      int32
	At      time.Time
	Size    int
	Padding bool
}

type ProbeLog struct {
	Clusters []ProbeCluster
	Ticks    []ProbeTick
	Packets  []ProbePacket
}

func (e *BandwidthEstimator) LogProbes(log *ProbeLog) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.probes.onCluster = func(c probeClusterConfig) {
		log.Clusters = append(log.Clusters, ProbeCluster{c.id, c.at, c.rate, rateBytes(c.rate, c.duration)})
	}
	e.probes.onProbe = func(id int32, at time.Time, bytes, padding int) {
		log.Ticks = append(log.Ticks, ProbeTick{id, at, bytes, padding})
	}
	e.probes.onPacket = func(id int32, at time.Time, size int, padding bool) {
		log.Packets = append(log.Packets, ProbePacket{id, at, size, padding})
	}
}

func (e *BandwidthEstimator) WithLock(f func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f()
}
