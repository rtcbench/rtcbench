package vp9_stats

import (
	"testing"

	"github.com/rtcbench/rtcbench/pkg/vp9"
)

func TestTickRequestsDuringStallAndStopsWhenInactive(t *testing.T) {
	stats := NewFrameStatistics(8)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now) })
	stats.Tick(1000)
	pd := vp9.PayloadDescriptor{B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	stats.Tick(3000999)
	if len(requests) != 0 {
		t.Fatalf("request before frame timeout: %v", requests)
	}
	for now := int64(3001000); now <= 10_001_000; now += 200_000 {
		stats.Tick(now)
	}
	if len(requests) != 1 || requests[0] != 3001000000 {
		t.Fatalf("stall without packets: %v", requests)
	}
}

func TestStallRequestsRepeatEveryStallWaitWhileMediaArrives(t *testing.T) {
	stats := NewFrameStatistics(8)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now/1000) })
	pd := vp9.PayloadDescriptor{B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	seq, ts := uint16(2), uint32(1000)
	for now := int64(34000); now <= 10_001_000; now += 33_333 {
		ts += 3000
		d := vp9.PayloadDescriptor{P: 1, B: 1, E: 1, F: 1, I: 1, M: 1, PictureID: seq, NumRefs: 1, PDiff: [3]uint8{1}}
		stats.AcceptPacket(now, seq, ts, 100, &d, true)
		seq++
	}
	if stats.framesComplete != 1 || len(requests) != 3 {
		t.Fatalf("complete=%d requests=%v", stats.framesComplete, requests)
	}
	for i, at := range requests {
		deadline := int64(1000 + (i+1)*3_000_000)
		if at < deadline || at >= deadline+33_333 {
			t.Fatalf("request %d at %d, want the first packet after %d: %v", i, at, deadline, requests)
		}
	}
}

func TestStartupRequestsRepeatEveryRetryInterval(t *testing.T) {
	stats := NewFrameStatistics(8)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now/1000) })
	for i := 0; i < 30; i++ {
		pd := vp9.PayloadDescriptor{P: 1, B: 1, E: 1}
		stats.AcceptPacket(1000+int64(i)*33_000, uint16(i), uint32(i*3000), 100, &pd, true)
	}
	want := []int64{1000, 232000, 430000, 628000, 826000}
	if len(requests) != len(want) {
		t.Fatalf("startup requests: %v", requests)
	}
	for i := range want {
		if requests[i] != want[i] {
			t.Fatalf("startup requests: %v, want %v", requests, want)
		}
	}
}

func TestTickSuppressesRequestsDuringKeyPictureReception(t *testing.T) {
	stats := NewFrameStatistics(8)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now/1000) })
	pd := vp9.PayloadDescriptor{P: 1, B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	if len(requests) != 1 || requests[0] != 1000 {
		t.Fatalf("first assembled delta frame did not request at once: %v", requests)
	}
	pd = vp9.PayloadDescriptor{B: 1}
	stats.AcceptPacket(101000, 1, 4600, 100, &pd, false)
	stats.Tick(201000)
	if len(requests) != 1 {
		t.Fatalf("request while a key packet is recent: %v", requests)
	}
	pd = vp9.PayloadDescriptor{SID: 1, DBit: 1, B: 1}
	stats.AcceptPacket(301100, 3, 4600, 100, &pd, false)
	stats.Tick(401000)
	if len(requests) != 1 {
		t.Fatalf("packet of the key picture did not suppress the request: %v", requests)
	}
	stats.Tick(600999)
	stats.Tick(601000)
	if len(requests) != 2 || requests[1] != 601000 {
		t.Fatalf("request did not resume on the next timeout: %v", requests)
	}
	pd = vp9.PayloadDescriptor{B: 1}
	stats.AcceptRecoveredPacket(700000, 1, 4600, 102, &pd, false)
	stats.Tick(801000)
	if len(requests) != 3 || requests[2] != 801000 {
		t.Fatalf("recovered key packet suppressed a request: %v", requests)
	}
	pd = vp9.PayloadDescriptor{E: 1}
	stats.AcceptPacket(802000, 2, 4600, 100, &pd, false)
	pd = vp9.PayloadDescriptor{SID: 1, DBit: 1, E: 1}
	stats.AcceptPacket(803000, 4, 4600, 100, &pd, true)
	stats.Tick(3802999)
	if stats.framesComplete != 1 || len(requests) != 3 {
		t.Fatalf("completed key did not restore the frame timeout: complete=%d requests=%v", stats.framesComplete, requests)
	}
}

func TestPaddingAndRepairsDoNotKeepRequestsActive(t *testing.T) {
	stats := NewFrameStatistics(8)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now/1000) })
	pd := vp9.PayloadDescriptor{B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	stats.Tick(3001000)
	stats.AcceptBytes(4901000, 0)
	stats.AcceptRecoveredPacket(4950000, 0, 1000, 102, &pd, true)
	stats.Tick(6001000)
	var sample VideoQualitySample
	stats.TakeSample(&sample)
	if len(requests) != 1 || sample.Sample.TotalBytes != 202 || sample.Sample.LastPacketClientReadTime != 4950000 {
		t.Fatalf("padding or repair kept requests going: requests=%v sample=%+v", requests, sample.Sample)
	}
	stats.AcceptPacket(6500000, 0, 1000, 100, &pd, true)
	stats.Tick(9001000)
	if len(requests) != 2 || requests[1] != 9001000 {
		t.Fatalf("late media packet did not count as activity: %v", requests)
	}
}

func TestTickPublishesZeroIntervals(t *testing.T) {
	stats := NewFrameStatistics(8)
	pd := vp9.PayloadDescriptor{B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	stats.Tick(1001000)
	var sample VideoQualitySample
	stats.TakeSample(&sample)
	if sample.IntervalBitrate != 800 || sample.IntervalFPS != 1 || sample.IntervalStartUS != 1000 || sample.IntervalEndUS != 1001000 {
		t.Fatalf("first timer interval: %+v", sample)
	}
	stats.EndSample()
	stats.Tick(5001000)
	stats.TakeSample(&sample)
	if sample.IntervalBitrate != 0 || sample.IntervalFPS != 0 || sample.IntervalStartUS != 4001000 || sample.IntervalEndUS != 5001000 || sample.Sample.TotalBytes != 0 {
		t.Fatalf("silent intervals: %+v", sample)
	}
}

func TestBytesMatchBytesReceived(t *testing.T) {
	stats := NewFrameStatistics(8)
	pd := vp9.PayloadDescriptor{B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 1000, &pd, true)
	stats.AcceptBytes(2000, 0)
	stats.AcceptBytes(3000, 300)
	pd.P = 1
	stats.AcceptRecoveredPacket(4000, 0, 1000, 1002, &pd, true)
	stats.AcceptPacket(5000, 1, 4000, 500, &pd, true)
	invalid := vp9.PayloadDescriptor{SID: maxLayerSpatialID + 1, B: 1, E: 1}
	stats.AcceptPacket(6000, 2, 4000, 200, &invalid, true)
	stats.Tick(1001000)
	var sample VideoQualitySample
	stats.TakeSample(&sample)
	if sample.Sample.TotalBytes != 3002 || sample.IntervalBitrate != 3002*8 {
		t.Fatalf("payload bytes: %+v", sample)
	}
}
