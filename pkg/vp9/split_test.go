package vp9

import (
	"slices"
	"testing"
)

func TestSplitAboutEquallyChromiumCases(t *testing.T) {
	for _, tc := range []struct {
		payload int
		limits  PayloadSizeLimits
		want    []int
	}{
		{13, PayloadSizeLimits{MaxPayloadLen: 5, LastPacketReductionLen: 2}, []int{5, 5, 3}},
		{13, PayloadSizeLimits{MaxPayloadLen: 5, FirstPacketReductionLen: 2}, []int{3, 5, 5}},
		{28, PayloadSizeLimits{MaxPayloadLen: 7, LastPacketReductionLen: 5}, []int{6, 6, 7, 7, 2}},
		{28, PayloadSizeLimits{MaxPayloadLen: 7, FirstPacketReductionLen: 5}, []int{1, 6, 7, 7, 7}},
		{24, PayloadSizeLimits{MaxPayloadLen: 7, LastPacketReductionLen: 5}, []int{5, 6, 6, 6, 1}},
		{20, PayloadSizeLimits{MaxPayloadLen: 30, FirstPacketReductionLen: 29, LastPacketReductionLen: 29, SinglePacketReductionLen: 10}, []int{20}},
		{20, PayloadSizeLimits{MaxPayloadLen: 30, SinglePacketReductionLen: 10}, []int{20}},
		{20, PayloadSizeLimits{MaxPayloadLen: 29, FirstPacketReductionLen: 3, LastPacketReductionLen: 1, SinglePacketReductionLen: 10}, []int{9, 11}},
		{20, PayloadSizeLimits{MaxPayloadLen: 0}, nil},
		{20, PayloadSizeLimits{MaxPayloadLen: 5, FirstPacketReductionLen: 5}, nil},
		{20, PayloadSizeLimits{MaxPayloadLen: 5, LastPacketReductionLen: 5}, nil},
		{1, PayloadSizeLimits{MaxPayloadLen: 10, SinglePacketReductionLen: 10}, nil},
		{2, PayloadSizeLimits{MaxPayloadLen: 10, SinglePacketReductionLen: 10}, []int{1, 1}},
		{1, PayloadSizeLimits{MaxPayloadLen: 11, SinglePacketReductionLen: 10}, []int{1}},
	} {
		if got := SplitAboutEqually(tc.payload, tc.limits); !slices.Equal(got, tc.want) {
			t.Errorf("%d bytes with %+v: %v, want %v", tc.payload, tc.limits, got, tc.want)
		}
	}
}

func TestSplitAboutEquallyRespectsLimits(t *testing.T) {
	limits := PayloadSizeLimits{MaxPayloadLen: 600, FirstPacketReductionLen: 500, LastPacketReductionLen: 550}
	sizes := SplitAboutEqually(1450, limits)
	sum := 0
	for i, n := range sizes {
		sum += n
		room := limits.MaxPayloadLen
		if i == 0 {
			room -= limits.FirstPacketReductionLen
		}
		if i == len(sizes)-1 {
			room -= limits.LastPacketReductionLen
		}
		if n <= 0 || n > room {
			t.Fatalf("packet %d of %v: %d bytes, room %d", i, sizes, n, room)
		}
	}
	if sum != 1450 {
		t.Fatalf("%v sums to %d", sizes, sum)
	}
}
