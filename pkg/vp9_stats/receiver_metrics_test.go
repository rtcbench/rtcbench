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
	stats.Tick(3001000)
	stats.Tick(3200999)
	if len(requests) != 1 || requests[0] != 3001000000 {
		t.Fatalf("stall request timing: %v", requests)
	}
	stats.Tick(3201000)
	stats.Tick(5001000)
	stats.Tick(7001000)
	if len(requests) != 2 || requests[1] != 3201000000 {
		t.Fatalf("stall retry or inactivity limit: %v", requests)
	}
}

func TestTickSuppressesRequestsDuringKeyPictureReception(t *testing.T) {
	stats := NewFrameStatistics(8)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now) })
	pd := vp9.PayloadDescriptor{P: 1, B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	pd.P, pd.E = 0, 0
	stats.AcceptPacket(101000, 1, 4600, 100, &pd, false)
	stats.Tick(300999)
	if len(requests) != 1 {
		t.Fatalf("request while key packets are recent: %v", requests)
	}
	stats.Tick(301000)
	if len(requests) != 2 || requests[1] != 301000000 {
		t.Fatalf("request did not resume after key packet timeout: %v", requests)
	}
	pd.B, pd.E = 0, 1
	stats.AcceptPacket(301100, 2, 4600, 100, &pd, true)
	if stats.framesComplete != 0 {
		t.Fatal("late packet restored an expired key picture")
	}
	pd.B = 1
	stats.AcceptPacket(302000, 3, 8200, 100, &pd, true)
	stats.Tick(3301999)
	if len(requests) != 2 {
		t.Fatalf("completed key did not restore frame timeout: %v", requests)
	}
}

func TestPaddingActivityKeepsRequestsActiveWithoutAddingBytes(t *testing.T) {
	stats := NewFrameStatistics(8)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now) })
	pd := vp9.PayloadDescriptor{P: 1, B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	stats.RecordPacketArrival(4901000)
	stats.Tick(5101000)
	var sample VideoQualitySample
	stats.TakeSample(&sample)
	if len(requests) != 2 || sample.Sample.TotalBytes != 100 || sample.Sample.LastPacketClientReadTime != 1000 || sample.IntervalBitrate != 0 {
		t.Fatalf("padding activity changed payload accounting or stopped requests: requests=%v sample=%+v", requests, sample)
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
