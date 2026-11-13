package vp9_stats

import (
	"testing"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

func TestTunedStartupKeyframeWait(t *testing.T) {
	r := tuning.Default().Receiver
	r.KeyframeRequest.StartupWait = time.Second
	stats := NewTunedFrameStatistics(32, r)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now) })
	pd := vp9.PayloadDescriptor{P: 1, B: 1}
	for i := 0; i < 33; i++ {
		stats.AcceptPacket(1000+int64(i)*1000, uint16(i), uint32(1000+i*3600), 100, &pd, false)
	}
	pd.B = 0
	stats.AcceptPacket(201000, 33, 116200, 100, &pd, false)
	stats.AcceptPacket(1000999, 34, 116200, 100, &pd, false)
	if len(requests) != 0 {
		t.Fatalf("requested before the tuned 1 s startup wait: %v", requests)
	}
	stats.AcceptPacket(1001000, 35, 116200, 100, &pd, false)
	if len(requests) != 1 || requests[0] != 1001000000 {
		t.Fatalf("no request at the tuned startup wait: %v", requests)
	}
}
