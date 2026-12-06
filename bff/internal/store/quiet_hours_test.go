package store

import (
	"testing"
	"time"
)

func TestQuietHoursBeijingBoundaries(t *testing.T) {
	for _, tc := range []struct {
		start, end, clock string
		want              bool
	}{
		{"23:00", "07:00", "22:59", false}, {"23:00", "07:00", "23:00", true}, {"23:00", "07:00", "00:00", true}, {"23:00", "07:00", "06:59", true}, {"23:00", "07:00", "07:00", false},
		{"09:00", "11:00", "10:30", true}, {"09:00", "11:00", "12:30", false},
	} {
		q := QuietHours{"pause_analysis", tc.start, tc.end}
		at, _ := time.ParseInLocation("15:04", tc.clock, beijing)
		if !q.Valid() || q.Active(at.UTC()) != tc.want {
			t.Fatal(tc)
		}
	}
	for _, q := range []QuietHours{{"pause_analysis", "7:00", "09:00"}, {"mute_alerts", "09:00", "09:00"}, {"other", "11:00", "12:00"}} {
		if q.Valid() {
			t.Fatal(q)
		}
	}
}
