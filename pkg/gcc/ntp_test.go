package gcc

import (
	"testing"
	"time"
)

func TestCompactNTP(t *testing.T) {
	for _, tc := range []struct {
		name string
		now  time.Time
		want uint32
	}{
		{"ntp epoch", time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC), 0},
		{"one and a half seconds", time.Date(1900, 1, 1, 0, 0, 1, 500_000_000, time.UTC), 0x00018000},
		{"last tick before wrap", time.Date(1900, 1, 1, 18, 12, 15, 999_999_999, time.UTC), 0xffffffff},
		{"seconds wrap", time.Date(1900, 1, 1, 18, 12, 16, 0, time.UTC), 0},
		{"unix epoch", time.Unix(0, 0), 0x7e800000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := compactNTP(tc.now); got != tc.want {
				t.Fatalf("compact NTP = %#08x, want %#08x", got, tc.want)
			}
		})
	}
}
