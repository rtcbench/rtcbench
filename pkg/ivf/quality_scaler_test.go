package ivf

import (
	"slices"
	"testing"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

// feed sends pictures of three layer frames at 25 fps for a duration, checking after each,
// and returns the first non-zero decision with the time it took. The layer quantizers share
// one time, as Chromium reports them.
func feed(q *qualityScaler, start time.Time, qps [3]int, d time.Duration) (int, time.Duration) {
	for t := start; t.Before(start.Add(d)); t = t.Add(40 * time.Millisecond) {
		for _, qp := range qps {
			q.report(t, qp)
		}
		if decision := q.check(t); decision != 0 {
			return decision, t.Sub(start)
		}
	}
	return 0, d
}

// Only the first layer frame of a picture moves the averages: a high top-layer quantizer
// behind a middling base layer changes nothing, a high base layer scales down.
func TestQualityScalerWeightsLayerFramesByTime(t *testing.T) {
	start := time.Unix(0, 0)
	q := newQualityScaler(start, tuning.Default().Encoder.QualityScaler)
	if decision, _ := feed(q, start, [3]int{160, 190, 230}, 20*time.Second); decision != 0 {
		t.Fatalf("decision=%d with a middling base layer", decision)
	}
	q = newQualityScaler(start, tuning.Default().Encoder.QualityScaler)
	// 60 frames take 0.8 s; the decision falls at the 2 s check.
	decision, after := feed(q, start, [3]int{212, 150, 150}, 10*time.Second)
	if decision != -1 || after < 1900*time.Millisecond || after > 2100*time.Millisecond {
		t.Fatalf("decision=%d after %v, want -1 at about 2 s", decision, after)
	}
	if !q.scaledDown || q.frames != 0 || q.high.set {
		t.Fatalf("a decision should reset the samples and slow the checks: %+v", q)
	}
}

func TestQualityScalerRaisesResolutionWhenTheSlowAverageIsLow(t *testing.T) {
	start := time.Unix(0, 0)
	q := newQualityScaler(start, tuning.Default().Encoder.QualityScaler)
	if decision, _ := feed(q, start, [3]int{212, 212, 212}, 10*time.Second); decision != -1 {
		t.Fatalf("decision=%d, want -1", decision)
	}
	// After scaling down, a middling quantizer changes nothing; a low one is accepted once the
	// slow average (about a 10 s time constant) has come down to the threshold, at a 5 s check.
	now := start.Add(10 * time.Second)
	if decision, _ := feed(q, now, [3]int{170, 170, 170}, 60*time.Second); decision != 0 {
		t.Fatalf("decision=%d at a quantizer between the thresholds", decision)
	}
	now = now.Add(60 * time.Second)
	decision, after := feed(q, now, [3]int{120, 120, 120}, 60*time.Second)
	if decision != 1 || after < 6*time.Second || after > 12*time.Second {
		t.Fatalf("decision=%d after %v, want +1 between 6 and 12 s", decision, after)
	}
}

func TestQualityScalerScalesDownOnDroppedPictures(t *testing.T) {
	start := time.Unix(0, 0)
	q := newQualityScaler(start, tuning.Default().Encoder.QualityScaler)
	var decision int
	for i := range 150 {
		now := start.Add(time.Duration(i) * 40 * time.Millisecond)
		if i%3 == 0 {
			q.report(now, 120)
		} else {
			q.dropped()
		}
		if decision = q.check(now); decision != 0 {
			break
		}
	}
	if decision != -1 {
		t.Fatalf("decision=%d with two of three pictures dropped", decision)
	}
}

var evenShares = []temporalShares{
	{rate: [3]float64{.25, .25, .5}, frames: [3]float64{.25, .25, .5}},
	{rate: [3]float64{.25, .25, .5}, frames: [3]float64{.25, .25, .5}},
	{rate: [3]float64{.25, .25, .5}, frames: [3]float64{.25, .25, .5}},
}

func dropPictures(d *frameDropper, targets []float64, from, pictures int, scale [3]float64, key func(int) bool) []bool {
	const dur = 40 * time.Millisecond
	drops := make([]bool, pictures)
	for i := range pictures {
		bits := make([]int, len(targets))
		for sid, target := range targets {
			bits[sid] = int(target * dur.Seconds() * scale[sid])
		}
		drops[i] = d.picture(targets, evenShares, TemporalLayerID(from+i, 3), bits, key(from+i), 100, dur)
	}
	return drops
}

func never(int) bool { return false }

// A recording at three times its encoder target empties libvpx's buffers within a few
// pictures; whole pictures are then dropped, never more than two before one is encoded.
func TestFrameDropperFollowsLibvpx(t *testing.T) {
	d := frameDropper{p: tuning.Default().Encoder.FrameDropper}
	targets := []float64{200_000, 300_000, 500_000}
	drops := dropPictures(&d, targets, 0, 150, [3]float64{3, 3, 3}, never)
	first, total, run := -1, 0, 0
	for i, dropped := range drops {
		if !dropped {
			run = 0
			continue
		}
		total++
		run++
		if first < 0 {
			first = i
		}
		if run > 2 {
			t.Fatalf("picture %d: %d drops in a row", i, run)
		}
	}
	if first < 3 || first > 8 || total < 90 || total > 100 {
		t.Fatalf("first drop at picture %d, %d of 150 dropped", first, total)
	}
	d.reset()
	for i, dropped := range dropPictures(&d, targets, 0, 150, [3]float64{1, 1, 1}, never) {
		if dropped {
			t.Fatalf("picture %d dropped on target", i)
		}
	}
}

func TestFrameDropperDropsForAnyLayer(t *testing.T) {
	d := frameDropper{p: tuning.Default().Encoder.FrameDropper}
	drops := dropPictures(&d, []float64{200_000, 300_000, 500_000}, 0, 100, [3]float64{.5, .5, 3}, never)
	if !slices.Contains(drops, true) {
		t.Fatal("an overloaded top layer did not drop the picture")
	}
	d.reset()
	if slices.Contains(dropPictures(&d, []float64{200_000, 300_000, 500_000}, 0, 100, [3]float64{3, 3, 3}, func(int) bool { return true }), true) {
		t.Fatal("a key picture was dropped")
	}
}

func TestFrameDropperCountsDropsUntilTheSecond(t *testing.T) {
	d := frameDropper{p: tuning.Default().Encoder.FrameDropper}
	targets := []float64{200_000, 300_000, 500_000}
	dropPictures(&d, targets, 0, 1, [3]float64{1, 1, 1}, never)
	low := func() {
		for sid := range d.layers {
			for tl := range d.layers[sid] {
				d.layers[sid][tl].level = 0
			}
		}
	}
	low()
	if !dropPictures(&d, targets, 1, 1, [3]float64{0, 0, 0}, never)[0] {
		t.Fatal("empty buffers did not drop the picture")
	}
	d.layers[0][0].level, d.layers[1][0].level, d.layers[2][0].level = 1e9, 1e9, 1e9
	dropPictures(&d, targets, 4, 1, [3]float64{0, 0, 0}, never)
	low()
	if !dropPictures(&d, targets, 5, 1, [3]float64{0, 0, 0}, never)[0] {
		t.Fatal("the second drop did not happen")
	}
	low()
	if dropPictures(&d, targets, 6, 1, [3]float64{0, 0, 0}, never)[0] {
		t.Fatal("the picture after the second drop was dropped")
	}
}

func TestFrameDropperDropsAfterEncoding(t *testing.T) {
	const dur = 40 * time.Millisecond
	targets := []float64{200_000, 300_000, 500_000}
	big := []int{200_000 * 2, 0, 0}
	d := frameDropper{p: tuning.Default().Encoder.FrameDropper}
	if !d.picture(targets, evenShares, 2, big, false, 100, dur) {
		t.Fatal("a base layer frame larger than its buffer was encoded")
	}
	d = frameDropper{p: tuning.Default().Encoder.FrameDropper}
	if d.picture(targets, evenShares, 2, big, false, worstQIndex, dur) {
		t.Fatal("a frame at the worst quantizer was dropped after encoding")
	}
	d = frameDropper{p: tuning.Default().Encoder.FrameDropper}
	if d.picture(targets, evenShares, 2, big, true, 100, dur) {
		t.Fatal("a key picture was dropped after encoding")
	}
}

func TestFrameDropperRestartsLayersThatTurnOn(t *testing.T) {
	d := frameDropper{p: tuning.Default().Encoder.FrameDropper}
	dropPictures(&d, []float64{200_000, 300_000, 500_000}, 0, 20, [3]float64{1, 1, 1}, never)
	dropPictures(&d, []float64{200_000, 300_000}, 20, 20, [3]float64{1, 1, 1}, never)
	if level := d.layers[2][2].level; level != 0 {
		t.Fatalf("a layer turned off kept %v bits", level)
	}
	if slices.Contains(dropPictures(&d, []float64{200_000, 300_000, 500_000}, 40, 8, [3]float64{1, 1, 1}, never), true) {
		t.Fatal("a layer turned on again started with an empty buffer")
	}
}

func TestDroppedPicturesReportTheLayerFramesLibvpxEmits(t *testing.T) {
	for _, tc := range []struct{ active, configured, want int }{{3, 3, 2}, {2, 3, 2}, {1, 3, 1}, {2, 2, 1}, {1, 1, 1}} {
		if got := droppedLayerFrames(tc.active, tc.configured); got != tc.want {
			t.Errorf("%d of %d layers: %d drop samples want %d", tc.active, tc.configured, got, tc.want)
		}
	}
}
