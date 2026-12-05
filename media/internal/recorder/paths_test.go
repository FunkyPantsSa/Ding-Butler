package recorder

import (
	"testing"
	"time"
)

func TestArchivedMediaPathUsesBeijingHour(t *testing.T) {
	for _, tc := range []struct {
		utc  string
		want string
	}{
		{"2026-12-04T15:59:59Z", "images/events/2026/12/04/23/cam1/snap.jpg"},
		{"2026-12-04T16:00:00Z", "images/events/2026/12/05/00/cam1/snap.jpg"},
		{"2026-12-31T16:00:00Z", "images/events/2027/01/01/00/cam1/snap.jpg"},
	} {
		t.Run(tc.utc, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, tc.utc)
			if err != nil {
				t.Fatal(err)
			}
			if got := archivedMediaPath("images/events", "cam1", "snap.jpg", at); got != tc.want {
				t.Fatalf("archive path = %q, want %q", got, tc.want)
			}
		})
	}
}
