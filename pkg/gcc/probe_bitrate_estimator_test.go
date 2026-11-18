package gcc

import (
	"math"
	"testing"
)

type probeFeedback struct {
	cluster          int32
	size             int
	sentMs, arriveMs int64
}

func estimateProbes(minProbes, minBytes int, feedback ...probeFeedback) (float64, bool, *probeBitrateEstimator) {
	var p probeBitrateEstimator
	var rate float64
	var ok bool
	for _, f := range feedback {
		r := packetResult{sent: (1_000_000 + f.sentMs) * 1000, recv: (1_000_000 + f.arriveMs) * 1000, size: f.size}
		rate, ok = p.handle(r, f.cluster, minProbes, minBytes)
	}
	return rate, ok, &p
}

func TestProbeBitrateEstimatorMatchesChromiumCases(t *testing.T) {
	const minProbes, minBytes = 5, 5000
	for _, tc := range []struct {
		name               string
		minProbes, minByte int
		feedback           []probeFeedback
		want               float64
	}{
		{"one cluster", minProbes, minBytes, []probeFeedback{{1, 1000, 0, 10}, {1, 1000, 10, 20}, {1, 1000, 20, 30}, {1, 1000, 30, 40}}, 800_000},
		{"too few probes", minProbes, minBytes, []probeFeedback{{1, 2000, 0, 10}, {1, 2000, 10, 20}, {1, 2000, 20, 30}}, 0},
		{"too few bytes", minProbes, 6000, []probeFeedback{{1, 800, 0, 10}, {1, 800, 10, 20}, {1, 800, 20, 30}, {1, 800, 30, 40}, {1, 800, 40, 50}}, 0},
		{"small cluster", minProbes, 1000, []probeFeedback{{1, 150, 0, 10}, {1, 150, 10, 20}, {1, 150, 20, 30}, {1, 150, 30, 40}, {1, 150, 40, 50}, {1, 150, 50, 60}}, 120_000},
		{"fast receive", minProbes, minBytes, []probeFeedback{{1, 1000, 0, 15}, {1, 1000, 10, 30}, {1, 1000, 20, 35}, {1, 1000, 30, 40}}, 800_000},
		{"too fast receive", minProbes, minBytes, []probeFeedback{{1, 1000, 0, 19}, {1, 1000, 10, 22}, {1, 1000, 20, 25}, {1, 1000, 40, 27}}, 0},
		{"slow receive", minProbes, minBytes, []probeFeedback{{1, 1000, 0, 10}, {1, 1000, 10, 40}, {1, 1000, 20, 70}, {1, 1000, 30, 85}}, 0.95 * 320_000},
		{"burst receive", minProbes, minBytes, []probeFeedback{{1, 1000, 0, 50}, {1, 1000, 10, 50}, {1, 1000, 20, 50}, {1, 1000, 40, 50}}, 0},
		{"last sent size left out", minProbes, minBytes, []probeFeedback{{1, 1000, 0, 10}, {1, 1000, 10, 20}, {1, 1000, 20, 30}, {1, 1000, 30, 40}, {1, 1500, 40, 50}}, 800_000},
		{"first received size left out", minProbes, minBytes, []probeFeedback{{1, 1500, 0, 10}, {1, 1000, 10, 20}, {1, 1000, 20, 30}, {1, 1000, 30, 40}}, 0.95 * 800_000},
	} {
		rate, ok, _ := estimateProbes(tc.minProbes, tc.minByte, tc.feedback...)
		if tc.want == 0 && ok || tc.want != 0 && (!ok || math.Abs(rate-tc.want) > 10) {
			t.Errorf("%s: rate %.0f ok %v, want %.0f", tc.name, rate, ok, tc.want)
		}
	}
}

func TestProbeBitrateEstimatorLargeCluster(t *testing.T) {
	var feedback []probeFeedback
	for i := range int64(25) {
		feedback = append(feedback, probeFeedback{1, 12500, i, i + 5})
	}
	if rate, ok, _ := estimateProbes(30, 312500, feedback...); !ok || math.Abs(rate-100_000_000) > 10 {
		t.Fatalf("rate %.0f ok %v", rate, ok)
	}
}

func TestProbeBitrateEstimatorClustersAndHistory(t *testing.T) {
	rate, _, p := estimateProbes(5, 5000, probeFeedback{1, 1000, 0, 10}, probeFeedback{1, 1000, 10, 20}, probeFeedback{1, 1000, 20, 30}, probeFeedback{1, 1000, 40, 60})
	if math.Abs(rate-0.95*480_000) > 10 {
		t.Fatalf("first cluster %.0f", rate)
	}
	feed := func(f probeFeedback) (float64, bool) {
		return p.handle(packetResult{sent: (1_000_000 + f.sentMs) * 1000, recv: (1_000_000 + f.arriveMs) * 1000, size: f.size}, f.cluster, 5, 5000)
	}
	if rate, _ := feed(probeFeedback{1, 1000, 50, 60}); math.Abs(rate-640_000) > 10 {
		t.Fatalf("first cluster grown %.0f", rate)
	}
	for _, f := range []probeFeedback{{2, 1000, 60, 70}, {2, 1000, 65, 77}, {2, 1000, 70, 84}, {2, 1000, 75, 90}} {
		rate, _ = feed(f)
	}
	if math.Abs(rate-0.95*1_200_000) > 10 {
		t.Fatalf("second cluster %.0f", rate)
	}
	if fetched, ok := p.fetchAndReset(); !ok || fetched != rate {
		t.Fatalf("fetched %.0f %v", fetched, ok)
	}
	if _, ok := p.fetchAndReset(); ok {
		t.Fatal("estimate not reset by fetch")
	}
	if _, ok := feed(probeFeedback{1, 1000, 6040, 6060}); ok {
		t.Fatal("a cluster last received more than 1 s earlier was kept")
	}
}
