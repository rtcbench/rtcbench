package gcc

import (
	"testing"
	"time"
)

func TestALRDetectorStartsAndEndsWithTheBudget(t *testing.T) {
	var d alrDetector
	d.setEstimatedBitrate(1_000_000)
	if d.budget.targetKbps != 650 || d.budget.maxBytes != 40625 {
		t.Fatalf("budget %d kbps, %d bytes", d.budget.targetKbps, d.budget.maxBytes)
	}
	now := time.Unix(1000, 0)
	send := func(bps int, d *alrDetector, duration time.Duration) {
		for end := now.Add(duration); now.Before(end); now = now.Add(10 * time.Millisecond) {
			d.onBytesSent(bps/800, now)
		}
	}
	send(900_000, &d, time.Second)
	if d.inALR {
		t.Fatal("application-limited while sending 90% of the estimate")
	}
	send(200_000, &d, 2*time.Second)
	if !d.inALR {
		t.Fatal("not application-limited at 20% of the estimate")
	}
	started := d.started
	send(200_000, &d, time.Second)
	if !d.started.Equal(started) {
		t.Fatal("start of the application-limited region moved")
	}
	send(900_000, &d, 2*time.Second)
	if d.inALR || !d.started.IsZero() {
		t.Fatal("application-limited region did not end at 90% of the estimate")
	}
}
