package ivf

import (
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

// A 3 Mbps recording into a 1 Mbps encoder target empties libvpx's buffer within a few
// pictures; every picture is then dropped until it refills, and every other one until it
// passes the water mark.
func TestFrameDropperFollowsLibvpx(t *testing.T) {
	d := frameDropper{p: tuning.Default().Encoder.FrameDropper}
	const dur = 40 * time.Millisecond
	drops, firstDrop := 0, -1
	for i := range 50 {
		if d.picture(1_000_000, 3_000_000/25, dur) {
			drops++
			if firstDrop < 0 {
				firstDrop = i
			}
		}
	}
	if firstDrop < 5 || firstDrop > 8 || drops < 15 || drops > 40 {
		t.Fatalf("first drop at picture %d, %d of 50 dropped", firstDrop, drops)
	}
	d.reset()
	for i := range 50 {
		if d.picture(1_000_000, 1_000_000/25, dur) {
			t.Fatalf("picture %d dropped on target", i)
		}
	}
}

func TestFrameDropperClearsDecimationOnRecovery(t *testing.T) {
	d := frameDropper{p: tuning.Default().Encoder.FrameDropper, bitsOff: 100, started: true}
	if d.picture(1000, 0, time.Millisecond) || d.count != 1 {
		t.Fatal("first low-buffer picture should be sent")
	}
	d.bitsOff = 500
	if d.picture(1000, 0, time.Millisecond) || d.count != 0 {
		t.Fatal("recovery retained a pending drop")
	}
	d.bitsOff = 100
	if d.picture(1000, 0, time.Millisecond) {
		t.Fatal("new low-buffer period inherited an old drop")
	}
}
