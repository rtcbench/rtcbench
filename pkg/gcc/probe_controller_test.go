package gcc

import (
	"math"
	"testing"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func withoutProbing() *tuning.WebRTC {
	w := tuning.Default()
	w.BandwidthEstimation.Probing.Enabled = false
	return &w
}

func probeRates(configs []probeClusterConfig) []float64 {
	rates := make([]float64, len(configs))
	for i, c := range configs {
		rates[i] = c.rate
	}
	return rates
}

func equalRates(got []probeClusterConfig, want ...float64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i].rate != want[i] {
			return false
		}
	}
	return true
}

func startedController(t *testing.T, change func(*tuning.Probing), maxAllocated float64) (*probeController, time.Time) {
	t.Helper()
	cfg := tuning.Default().BandwidthEstimation.Probing
	if change != nil {
		change(&cfg)
	}
	c := newProbeController(&cfg)
	t0 := time.Unix(1000, 0)
	if probes := c.setBitrates(5_000, 300_000, math.Inf(1), t0); len(probes) != 0 {
		t.Fatal("probed before the network was available")
	}
	if maxAllocated > 0 {
		c.onMaxTotalAllocatedBitrate(maxAllocated, t0)
	}
	probes := c.onNetworkAvailability(true, t0)
	if !equalRates(probes, 900_000, 1_800_000) {
		t.Fatalf("initial probes %v, want 900 kbps and 1.8 Mbps", probeRates(probes))
	}
	for i, p := range probes {
		if p.id != int32(i+1) || p.duration != 15*time.Millisecond || p.minProbeDelta != 2*time.Millisecond && cfg.MinProbeDelta == 2*time.Millisecond || p.probes != 5 {
			t.Fatalf("cluster %d: %+v", i, p)
		}
	}
	return &c, t0
}

func TestProbeControllerInitialAndFurtherProbes(t *testing.T) {
	c, t0 := startedController(t, nil, 0)
	at := t0.Add(100 * time.Millisecond)
	if probes := c.setEstimatedBitrate(1_200_000, delayBasedLimited, at); len(probes) != 0 {
		t.Fatal("probed further below 0.7 x the last probe")
	}
	if probes := c.setEstimatedBitrate(1_800_000, delayBasedLimited, at); !equalRates(probes, 3_600_000) || probes[0].id != 3 {
		t.Fatalf("further probe %v, want 3.6 Mbps", probeRates(probes))
	}
	if probes := c.setEstimatedBitrate(3_600_000, delayBasedLimited, at); !equalRates(probes, 5_000_000) {
		t.Fatalf("further probe %v, want the 5 Mbps limit", probeRates(probes))
	}
	if probes := c.setEstimatedBitrate(5_000_000, delayBasedLimited, at); len(probes) != 0 || c.state != probeComplete {
		t.Fatal("probing continued past the limit")
	}
}

func TestProbeControllerTestingConfigurationSteps(t *testing.T) {
	c, t0 := startedController(t, func(p *tuning.Probing) {
		p.FurtherExponentialProbeScale, p.MinProbeDelta, p.SkipIfEstimateLargerThanFractionOfMax = 1.5, 20*time.Millisecond, 0.9
	}, 3_000_000)
	if probes := c.setEstimatedBitrate(1_800_000, delayBasedLimited, t0); !equalRates(probes, 2_700_000) || probes[0].minProbeDelta != 20*time.Millisecond {
		t.Fatalf("further probe %v, want 1.5 x 1.8 Mbps", probeRates(probes))
	}
	if probes := c.setEstimatedBitrate(2_710_000, delayBasedLimited, t0); len(probes) != 0 || c.state != probeComplete {
		t.Fatal("probed with the estimate above 0.9 x the maximum allocated rate")
	}
}

func TestProbeControllerLimitsProbesToTwiceTheAllocation(t *testing.T) {
	c, t0 := startedController(t, nil, 1_500_000)
	if probes := c.setEstimatedBitrate(1_800_000, delayBasedLimited, t0); !equalRates(probes, 3_000_000) || c.state != probeComplete {
		t.Fatalf("probe %v, want 2 x 1.5 Mbps and no further probing", probeRates(probes))
	}
}

func TestProbeControllerStopsOnDelayIncreaseAndTimeout(t *testing.T) {
	c, t0 := startedController(t, nil, 0)
	if probes := c.setEstimatedBitrate(1_800_000, delayBasedLimitedDelayIncreased, t0); len(probes) != 0 {
		t.Fatal("probed while the delay detector was not normal")
	}
	c, t0 = startedController(t, nil, 0)
	c.process(t0.Add(time.Second))
	if c.state != probeWaitingForResult {
		t.Fatal("gave up waiting at exactly 1 s")
	}
	c.process(t0.Add(time.Second + time.Millisecond))
	if probes := c.setEstimatedBitrate(1_800_000, delayBasedLimited, t0.Add(1100*time.Millisecond)); c.state != probeComplete || len(probes) != 0 {
		t.Fatal("a result after the 1 s wait started another probe")
	}
}

func TestProbeControllerProbesAfterLargeDropOnlyAroundALR(t *testing.T) {
	c, t0 := startedController(t, nil, 0)
	c.setEstimatedBitrate(5_000_000, delayBasedLimited, t0)
	c.setEstimatedBitrate(5_000_000, delayBasedLimited, t0)
	drop := t0.Add(6 * time.Second)
	c.setEstimatedBitrate(2_000_000, delayBasedLimited, drop)
	if probes := c.requestProbe(drop.Add(time.Second)); len(probes) != 0 {
		t.Fatal("probed after a drop outside ALR")
	}
	c.setALRStartTime(drop, true)
	if probes := c.requestProbe(drop.Add(time.Second)); !equalRates(probes, 4_250_000) {
		t.Fatalf("drop probe %v, want 0.85 x 5 Mbps", probeRates(probes))
	}
	if probes := c.requestProbe(drop.Add(2 * time.Second)); len(probes) != 0 {
		t.Fatal("probed again within 5 s")
	}
	c.setEstimatedBitrate(5_000_000, delayBasedLimited, drop.Add(6*time.Second))
	c.setEstimatedBitrate(2_000_000, delayBasedLimited, drop.Add(7*time.Second))
	c.setALRStartTime(time.Time{}, false)
	c.setALREndedTime(drop.Add(7 * time.Second))
	if probes := c.requestProbe(drop.Add(9 * time.Second)); !equalRates(probes, 4_250_000) {
		t.Fatalf("probe 2 s after ALR ended %v", probeRates(probes))
	}
	c.setEstimatedBitrate(5_000_000, delayBasedLimited, drop.Add(15*time.Second))
	c.setEstimatedBitrate(2_000_000, delayBasedLimited, drop.Add(15*time.Second))
	if probes := c.requestProbe(drop.Add(21 * time.Second)); len(probes) != 0 {
		t.Fatal("probed more than 5 s after the drop")
	}
}

func TestProbeControllerAllocationProbesInALR(t *testing.T) {
	c, t0 := startedController(t, nil, 0)
	c.setEstimatedBitrate(1_000_000, delayBasedLimited, t0)
	c.process(t0.Add(2 * time.Second))
	if probes := c.onMaxTotalAllocatedBitrate(1_500_000, t0.Add(2*time.Second)); len(probes) != 0 {
		t.Fatal("allocation probe outside ALR")
	}
	c.setALRStartTime(t0, true)
	if probes := c.onMaxTotalAllocatedBitrate(1_500_000, t0.Add(3*time.Second)); len(probes) != 0 {
		t.Fatal("allocation probe without a change of the allocation")
	}
	if probes := c.onMaxTotalAllocatedBitrate(1_800_000, t0.Add(3*time.Second)); !equalRates(probes, 1_800_000, 2_000_000) || c.state != probeWaitingForResult {
		t.Fatalf("allocation probes %v, want 1 x the allocation and 2 x the estimate", probeRates(probes))
	}
}

func TestProbeControllerPeriodicALRProbingIsOffForCameraVideo(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		c, t0 := startedController(t, func(p *tuning.Probing) { p.PeriodicALRProbing = enabled }, 0)
		c.setEstimatedBitrate(1_000_000, delayBasedLimited, t0)
		c.process(t0.Add(2 * time.Second))
		c.setALRStartTime(t0.Add(2*time.Second), true)
		probes := c.process(t0.Add(7 * time.Second))
		if enabled != equalRates(probes, 2_000_000) || !enabled && len(probes) != 0 {
			t.Fatalf("periodic ALR probing %v: %v", enabled, probeRates(probes))
		}
	}
}
