package gcc_test

import (
	"testing"
	"time"

	"github.com/rtcbench/rtcbench/pkg/gcc"
	"github.com/rtcbench/rtcbench/pkg/pionutil"
	"github.com/rtcbench/rtcbench/pkg/vp9_stats"
)

func TestLoopbackJoinProbesAndClimbsToTheTopLayer(t *testing.T) {
	if testing.Short() {
		t.Skip("loopback join probing")
	}
	probes := &gcc.ProbeLog{}
	var estimator *gcc.BandwidthEstimator
	profile := &pionutil.ImpairmentProfile{Name: "join", BandwidthBps: 10_000_000, BaseLatency: 20 * time.Millisecond, Seed: 7}
	loop := startControlLoop(t, profile, []int{200_000, 800_000, 2_500_000}, 3_500_000, &controlLoopSource{}, func(e *gcc.BandwidthEstimator) {
		estimator = e
		e.LogProbes(probes)
	})
	var top time.Duration
	var layers []int
	for elapsed := 100 * time.Millisecond; elapsed <= 5*time.Second; elapsed += 100 * time.Millisecond {
		time.Sleep(time.Until(loop.started.Add(elapsed)))
		loop.statsMu.Lock()
		loop.stats.Tick(time.Now().UnixMicro())
		var sample vp9_stats.VideoQualitySample
		loop.stats.TakeSample(&sample)
		loop.statsMu.Unlock()
		layers = append(layers, int(sample.FrameSID))
		if sample.FrameSID == 2 && top == 0 {
			top = elapsed
		}
		if elapsed%time.Second == 0 {
			t.Logf("%v target=%d stats=%v", elapsed, loop.estimator.GetTargetBitrate(), loop.estimator.GetStats())
		}
	}
	t.Logf("top spatial layer of each 100 ms from the join: %v", layers)
	var clusters []gcc.ProbeCluster
	var ticks []gcc.ProbeTick
	var packets []gcc.ProbePacket
	estimator.WithLock(func() {
		clusters = append(clusters, probes.Clusters...)
		ticks = append(ticks, probes.Ticks...)
		packets = append(packets, probes.Packets...)
	})
	for _, c := range clusters {
		var first, last time.Time
		count, bytes, padding, media, paddingBytes := 0, 0, 0, 0, 0
		for _, k := range ticks {
			if k.ID == c.ID {
				if count == 0 {
					first = k.At
				}
				last = k.At
				count++
				bytes += k.Bytes
			}
		}
		sizeLast := 0
		for _, p := range packets {
			if p.ID == c.ID {
				if p.Padding {
					padding++
					paddingBytes += p.Size
				} else {
					media++
				}
				sizeLast = p.Size
			}
		}
		rate := 0.0
		if span := last.Sub(first); span > 0 {
			rate = float64((bytes-sizeLast)*8) / span.Seconds()
		}
		t.Logf("cluster %d: %.0f bps requested %v after the join; %d probes %v..%v after the join, %d bytes (min %d), %d padding packets (%d bytes) and %d other packets, sent at %.0f bps",
			c.ID, c.RateBps, c.At.Sub(loop.started).Round(time.Millisecond), count, first.Sub(loop.started).Round(100*time.Microsecond), last.Sub(loop.started).Round(100*time.Microsecond), bytes, c.MinBytes, padding, paddingBytes, media, rate)
	}
	t.Logf("top spatial layer first received %v after the join", top)
	if len(clusters) < 2 || clusters[0].RateBps != 900_000 || clusters[1].RateBps != 1_800_000 {
		t.Fatalf("join clusters %+v, want 900 kbps and 1.8 Mbps", clusters)
	}
	if top == 0 || top > 3*time.Second {
		t.Fatalf("top layer after %v", top)
	}
}
