package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Quiet hours use Beijing civil time regardless of container timezone.
var beijing = time.FixedZone("UTC+8", 8*60*60)

type QuietHours struct {
	Mode  string `json:"mode"`
	Start string `json:"start"`
	End   string `json:"end"`
}

func (q QuietHours) Valid() bool {
	if q.Mode == "off" {
		return true
	}
	if q.Mode != "pause_analysis" && q.Mode != "mute_alerts" {
		return false
	}
	for _, value := range []string{q.Start, q.End} {
		t, err := time.Parse("15:04", value)
		if err != nil || t.Format("15:04") != value {
			return false
		}
	}
	return q.Start != q.End
}
func (q QuietHours) Active(at time.Time) bool {
	if q.Mode == "" || q.Mode == "off" {
		return false
	}
	clock := at.In(beijing).Format("15:04")
	if q.Start > q.End {
		return clock >= q.Start || clock < q.End
	}
	return clock >= q.Start && clock < q.End
}
func (s *Store) QuietHours(ctx context.Context) (QuietHours, error) {
	var cfg struct {
		Quiet QuietHours `json:"quiet_hours"`
	}
	raw, err := s.GetSetting(ctx, "notifications")
	if errors.Is(err, sql.ErrNoRows) {
		return cfg.Quiet, nil
	}
	if err != nil {
		return cfg.Quiet, err
	}
	err = json.Unmarshal([]byte(raw), &cfg)
	return cfg.Quiet, err
}
