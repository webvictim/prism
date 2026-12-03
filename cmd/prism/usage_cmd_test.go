package main

import (
	"testing"
	"time"
)

// "today" starts at local midnight, not UTC midnight, which in California
// is 4 pm the day before; the week is today and the six days before it.
func TestUsageSinceIsLocalMidnight(t *testing.T) {
	pst := time.FixedZone("PST", -8*3600)
	now := time.Date(2026, 12, 2, 9, 0, 0, 0, pst)
	for _, tc := range []struct {
		daysBack int
		want     time.Time
	}{
		{0, time.Date(2026, 12, 2, 0, 0, 0, 0, pst)},
		{6, time.Date(2026, 11, 26, 0, 0, 0, 0, pst)},
	} {
		if got := usageSince(now, tc.daysBack); !got.Equal(tc.want) {
			t.Errorf("usageSince(%s, %d) = %s, want %s", now, tc.daysBack, got, tc.want)
		}
	}
}
