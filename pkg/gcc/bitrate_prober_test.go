package gcc

import (
	"testing"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func TestBitrateProberClusterSizeAndTiming(t *testing.T) {
	cfg := tuning.Default().BandwidthEstimation.Probing
	p := newBitrateProber(&cfg)
	t0 := time.Unix(1000, 0)
	p.createCluster(probeClusterConfig{at: t0, rate: 900_000, duration: 15 * time.Millisecond, minProbeDelta: 2 * time.Millisecond, probes: 5, id: 1})
	if p.isProbing() || p.recommendedMinProbeSize() != 225 || p.clusters[0].minBytes != 1688 {
		t.Fatalf("probing %v recommended %d min bytes %d", p.isProbing(), p.recommendedMinProbeSize(), p.clusters[0].minBytes)
	}
	p.onIncomingPacket(199)
	if p.isProbing() {
		t.Fatal("a packet below 200 bytes started the cluster")
	}
	p.onIncomingPacket(200)
	if _, immediate, ok := p.nextProbeTime(); !p.isProbing() || !ok || !immediate {
		t.Fatal("cluster not started at once by a 200-byte packet")
	}
	now := t0
	for i := 1; i <= 6; i++ {
		if c := p.currentCluster(now); c == nil || c.id != 1 {
			t.Fatalf("probe %d: cluster %+v", i, c)
		}
		p.probeSent(now, 300)
		next, _, ok := p.nextProbeTime()
		if i < 6 {
			if want := t0.Add(time.Duration(i*300*8_000_000/900_000) * time.Microsecond); !ok || !next.Equal(want) {
				t.Fatalf("probe %d: next %v want %v", i, next.Sub(t0), want.Sub(t0))
			}
			now = next
		} else if ok || p.isProbing() {
			t.Fatal("cluster not finished after 6 probes and 1800 bytes")
		}
	}
	if probes, bytes, ok := p.info(1); !ok || probes != 5 || bytes != 1688 {
		t.Fatalf("cluster info %d %d %v", probes, bytes, ok)
	}
}

func TestBitrateProberDropsLateAndOldClusters(t *testing.T) {
	cfg := tuning.Default().BandwidthEstimation.Probing
	p := newBitrateProber(&cfg)
	t0 := time.Unix(1000, 0)
	cluster := func(id int32, at time.Time) probeClusterConfig {
		return probeClusterConfig{at: at, rate: 1_800_000, duration: 15 * time.Millisecond, minProbeDelta: 2 * time.Millisecond, probes: 5, id: id}
	}
	p.createCluster(cluster(1, t0))
	p.createCluster(cluster(2, t0))
	p.onIncomingPacket(1200)
	p.probeSent(t0, 1200)
	next, _, _ := p.nextProbeTime()
	if c := p.currentCluster(next.Add(10 * time.Millisecond)); c == nil || c.id != 1 {
		t.Fatal("cluster dropped at exactly 10 ms late")
	}
	if c := p.currentCluster(next.Add(10*time.Millisecond + time.Microsecond)); c == nil || c.id != 2 {
		t.Fatal("late cluster not dropped")
	}
	p.createCluster(cluster(3, t0.Add(5*time.Second+time.Millisecond)))
	if len(p.clusters) != 1 || p.clusters[0].id != 3 {
		t.Fatalf("clusters older than 5 s kept: %d", len(p.clusters))
	}
}
