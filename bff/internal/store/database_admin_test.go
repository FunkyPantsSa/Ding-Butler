package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func adminExec(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func adminCount(t *testing.T, s *Store, table string) int64 {
	t.Helper()
	var count int64
	if err := s.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func adminEvent(t *testing.T, s *Store, id, status string, at int64) {
	t.Helper()
	_, err := s.InsertBusinessEvent(context.Background(), BusinessEvent{ID: id, StreamID: "cam1", EventType: "fall", Severity: "high", DedupKey: id, Status: status, OccurredAt: at, CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
}

func adminOutbox(t *testing.T, s *Store, id, event, status string, at int64) {
	t.Helper()
	adminExec(t, s, `INSERT INTO notification_outbox (id,business_event_id,channel,payload_json,status,created_at) VALUES (?,?, 'console','{}',?,?)`, id, event, status, at)
}

func TestHistoryCleanupProtectsUnfinishedMediaArchives(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	old := time.Now().Add(-24 * time.Hour).UnixMilli()
	adminEvent(t, s, "pending-archive", "acked", old)
	for _, ref := range []MediaRef{
		{RefID: "pending-event-snapshot", BusinessEventID: "pending-archive", Path: "images/events/cam1/snap_event.jpg"},
		{RefID: "pending-manual-snapshot", Path: "images/snapshots/cam1/snap_manual.jpg", ExpiresAt: old},
	} {
		ref.Kind, ref.StreamID, ref.CreatedAt = "snapshot", "cam1", old
		if err := s.InsertMediaRef(ctx, ref); err != nil {
			t.Fatal(err)
		}
		adminExec(t, s, `INSERT INTO media_archive_jobs(path) VALUES (?)`, ref.Path)
	}
	request := CleanupRequest{Scope: "history", RetainHours: 1}
	preview, err := s.PreviewDatabaseCleanup(ctx, request)
	if err != nil || preview.Counts["media_refs"] != 0 || preview.Counts["business_events"] != 0 {
		t.Fatalf("unfinished media must be protected: %+v %v", preview, err)
	}
	adminExec(t, s, `DELETE FROM media_archive_jobs`)
	preview, err = s.PreviewDatabaseCleanup(ctx, request)
	if err != nil || preview.Counts["media_refs"] != 2 || preview.Counts["business_events"] != 1 {
		t.Fatalf("regular retention must resume after archiving: %+v %v", preview, err)
	}
}

func TestDatabaseCleanupPreviewAndProtectedHistory(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	old := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	for _, item := range []struct{ id, status string }{{"acked", "acked"}, {"confirmed", "confirmed"}, {"false", "false_positive"}, {"open", "open"}, {"notified", "notified"}, {"notify-pending", "acked"}, {"notify-failed", "acked"}, {"clip-pending", "acked"}} {
		adminEvent(t, s, item.id, item.status, old)
	}
	adminEvent(t, s, "recent", "acked", time.Now().UnixMilli())
	adminOutbox(t, s, "old-sent", "acked", "sent", old)
	adminOutbox(t, s, "pending", "notify-pending", "pending", old)
	adminOutbox(t, s, "failed", "notify-failed", "failed", old)
	adminExec(t, s, `INSERT INTO event_clip_jobs (business_event_id,stream_id,occurred_at,next_attempt_at) VALUES ('clip-pending','cam1',?,?)`, old, old)
	adminExec(t, s, `INSERT INTO event_clip_jobs (business_event_id,stream_id,occurred_at,status,next_attempt_at) VALUES ('acked','cam1',?,'failed',?)`, old, old)
	for _, event := range []string{"acked", "open"} {
		if err := s.RecordFalsePositive(ctx, "cam1", "fall", "c0_0", event); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertMediaRef(ctx, MediaRef{RefID: event, BusinessEventID: event, StreamID: "cam1", Kind: "clip", Path: "private-path", CreatedAt: old}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.InsertDetectionEvent(ctx, DetectionEventRow{EventID: "old-det", SessionID: "s", StreamID: "cam1", Type: "PERSON", WallTimeMS: old, CreatedAt: old}); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []MediaRef{
		{RefID: "expired-temp", Kind: "snapshot", ExpiresAt: old},
		{RefID: "permanent-temp", Kind: "snapshot"},
		{RefID: "future-temp", Kind: "snapshot", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()},
		{RefID: "calibration", Kind: "calibration", ExpiresAt: old},
		{RefID: "linked-calibration", Kind: "snapshot", ExpiresAt: old},
		{RefID: "live-segment", Kind: "segment", Path: "active.mp4", ExpiresAt: old},
	} {
		ref.CreatedAt, ref.StreamID = old, "cam1"
		if err := s.InsertMediaRef(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	adminExec(t, s, `UPDATE calibrations SET snapshot_ref = 'linked-calibration'`)
	adminExec(t, s, `INSERT INTO segments (segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,created_at) VALUES ('seg','cam1','active.mp4',1,2,?, ?,?)`, old, old+1, old)

	request := CleanupRequest{Scope: "history", RetainHours: 168}
	preview, err := s.PreviewDatabaseCleanup(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	for table, want := range map[string]int64{"business_events": 3, "detection_events": 1, "media_refs": 2, "notification_outbox": 1, "event_clip_jobs": 1, "false_positive_feedback": 1} {
		if preview.Counts[table] != want {
			t.Errorf("preview %s = %d, want %d", table, preview.Counts[table], want)
		}
	}
	if adminCount(t, s, "business_events") != 9 || adminCount(t, s, "media_refs") != 8 {
		t.Fatal("preview changed stored data")
	}
	request.Confirm, request.BeforeMS = true, preview.BeforeMS
	deleted, err := s.CleanupDatabase(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	for table, count := range preview.Counts {
		if deleted[table] != count {
			t.Errorf("deleted %s = %d; preview = %d", table, deleted[table], count)
		}
	}
	for _, id := range []string{"open", "notified", "notify-pending", "notify-failed", "clip-pending", "recent"} {
		if _, err := s.GetBusinessEvent(ctx, id); err != nil {
			t.Errorf("protected event %s was deleted: %v", id, err)
		}
	}
	for _, table := range []string{"streams", "settings", "calibrations", "segments"} {
		if adminCount(t, s, table) == 0 {
			t.Errorf("protected table %s was cleared", table)
		}
	}
}

func TestDatabaseCleanupUsesFixedPreviewBoundaryAndConfirmation(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	preview, err := s.PreviewDatabaseCleanup(ctx, CleanupRequest{Scope: "detections", RetainHours: 168})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		id string
		at int64
	}{{"before", preview.BeforeMS - 1}, {"boundary", preview.BeforeMS}, {"after", preview.BeforeMS + 1}} {
		if err := s.InsertDetectionEvent(ctx, DetectionEventRow{EventID: item.id, SessionID: "s", StreamID: "cam1", Type: "PERSON", WallTimeMS: item.at, CreatedAt: item.at}); err != nil {
			t.Fatal(err)
		}
	}
	for _, request := range []CleanupRequest{
		{Scope: "detections", RetainHours: 168, BeforeMS: preview.BeforeMS},
		{Scope: "detections", RetainHours: 168, BeforeMS: time.Now().UnixMilli(), Confirm: true},
		{Scope: "detections", RetainHours: 168, BeforeMS: preview.BeforeMS - (16 * time.Minute).Milliseconds(), Confirm: true},
		{Scope: "all", RetainHours: 168, BeforeMS: preview.BeforeMS, Confirm: true},
		{Scope: "history", RetainHours: 0, BeforeMS: preview.BeforeMS, Confirm: true},
		{Scope: "history", RetainHours: 87601, BeforeMS: preview.BeforeMS, Confirm: true},
	} {
		if _, err := s.CleanupDatabase(ctx, request); !errors.Is(err, ErrCleanupRequest) {
			t.Fatalf("invalid request accepted: %+v: %v", request, err)
		}
	}
	deleted, err := s.CleanupDatabase(ctx, CleanupRequest{Scope: "detections", RetainHours: 168, BeforeMS: preview.BeforeMS, Confirm: true})
	if err != nil || deleted["detection_events"] != 1 || adminCount(t, s, "detection_events") != 2 {
		t.Fatalf("cutoff was moved: deleted=%v err=%v", deleted, err)
	}
}

func TestDatabaseCleanupSupportsOneHourRetention(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	started := time.Now()
	preview, err := s.PreviewDatabaseCleanup(ctx, CleanupRequest{Scope: "detections", RetainHours: 1})
	if err != nil {
		t.Fatal(err)
	}
	cutoff := time.UnixMilli(preview.BeforeMS)
	if cutoff.Before(started.Add(-time.Hour-time.Second)) || cutoff.After(time.Now().Add(-time.Hour+time.Second)) {
		t.Fatalf("one-hour cleanup cutoff = %s, expected about one hour ago", cutoff)
	}
	if preview.RetainHours != 1 {
		t.Fatalf("preview returned %d retention hours, want 1", preview.RetainHours)
	}
}

func TestDatabaseCleanupRollbackIsAtomic(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	old := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	adminEvent(t, s, "acked", "acked", old)
	adminOutbox(t, s, "sent", "acked", "sent", old)
	adminExec(t, s, `CREATE TRIGGER protect_events BEFORE DELETE ON business_events BEGIN SELECT RAISE(ABORT, 'test failure'); END`)
	preview, err := s.PreviewDatabaseCleanup(ctx, CleanupRequest{Scope: "history", RetainHours: 168})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CleanupDatabase(ctx, CleanupRequest{Scope: "history", RetainHours: 168, BeforeMS: preview.BeforeMS, Confirm: true}); err == nil {
		t.Fatal("forced delete failure was ignored")
	}
	if adminCount(t, s, "notification_outbox") != 1 || adminCount(t, s, "business_events") != 1 {
		t.Fatal("failed cleanup partially deleted history")
	}
}

func TestDatabaseBrowserWhitelistsAndHidesSensitiveValues(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	adminExec(t, s, `CREATE TABLE IF NOT EXISTS mi_account_credentials (id INTEGER PRIMARY KEY, user_id TEXT NOT NULL, encrypted_payload TEXT NOT NULL, updated_at INTEGER NOT NULL)`)
	adminExec(t, s, `INSERT INTO mi_account_credentials (id,user_id,encrypted_payload,updated_at) VALUES (1,'private-mi-user','test-encrypted-payload',?)`, time.Now().UnixMilli())
	adminExec(t, s, `UPDATE streams SET internal_rtsp_url='rtsp://secret:password@camera', mi_device_id='private-id'`)
	if err := s.PutSetting(ctx, "private", `{"webhook_url":"https://secret.example/token"}`); err != nil {
		t.Fatal(err)
	}
	for _, table := range databaseTables {
		page, err := s.BrowseDatabase(ctx, table.name, 1, 25)
		if err != nil {
			t.Fatalf("browse %s: %v", table.name, err)
		}
		raw, _ := json.Marshal(page)
		for _, secret := range []string{"rtsp://", "password", "private-id", "secret.example", "value_json", "internal_rtsp_url"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("browser exposed %q in %s", secret, table.name)
			}
		}
	}
	if _, err := s.BrowseDatabase(ctx, "streams; DROP TABLE streams", 1, 25); !errors.Is(err, ErrDatabaseTable) {
		t.Fatal("unlisted table was accepted")
	}
	if _, err := s.BrowseDatabase(ctx, "mi_account_credentials", 1, 25); !errors.Is(err, ErrDatabaseTable) {
		t.Fatal("Xiaomi credential table was exposed")
	}
	for _, page := range []int{0, -1, 1000001} {
		if _, err := s.BrowseDatabase(ctx, "streams", page, 25); err == nil {
			t.Fatalf("invalid page %d accepted", page)
		}
	}
	overview, err := s.DatabaseOverview(ctx)
	if err != nil || overview.Driver != "sqlite" || overview.SizeBytes <= 0 || len(overview.Tables) != len(databaseTables) {
		t.Fatalf("invalid overview: %+v %v", overview, err)
	}
	for _, table := range overview.Tables {
		if table.Name == "mi_account_credentials" {
			t.Fatal("database overview exposed the Xiaomi credential table")
		}
	}
}

func TestAutomaticRetentionKeepsAlertsAndRetryableWork(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	old := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	adminEvent(t, s, "acked", "acked", old)
	adminOutbox(t, s, "sent", "acked", "sent", old)
	adminOutbox(t, s, "failed", "acked", "failed", old)
	adminOutbox(t, s, "pending", "acked", "pending", old)
	deleted, err := s.PurgeRetentionData(ctx, time.Now().Add(-7*24*time.Hour).UnixMilli())
	if err != nil || deleted["notification_outbox"] != 1 {
		t.Fatalf("retention: %v %v", deleted, err)
	}
	if adminCount(t, s, "business_events") != 1 || adminCount(t, s, "notification_outbox") != 2 {
		t.Fatal("automatic retention removed alert history or retryable work")
	}
	for _, days := range []int{0, -1, 3651} {
		adminExec(t, s, `UPDATE settings SET value_json = ? WHERE key = 'notifications'`, `{"retain_days":`+jsonInt(days)+`}`)
		if got := s.RetentionDays(ctx); got != 7 {
			t.Fatalf("invalid retention %d did not fall back: %d", days, got)
		}
	}
}

func jsonInt(value int) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func TestDatabaseCleanupKeepsPromotedAndLegacyCalibrationReferences(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		for _, referenceForm := range []string{"id", "url", "path", "kind", "segment"} {
			for _, attached := range []bool{false, true} {
				name := referenceForm + "/automatic=" + jsonBool(automatic) + "/event=" + jsonBool(attached)
				t.Run(name, func(t *testing.T) {
					s := openTestStore(t, ":memory:")
					ctx := context.Background()
					old := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
					ref := MediaRef{RefID: "protected", StreamID: "cam1", Kind: "snapshot", Path: "images/snapshots/cam1/snap_base.jpg", ExpiresAt: old, CreatedAt: old}
					if attached {
						adminEvent(t, s, "calibration-source", "acked", old)
						ref.BusinessEventID = "calibration-source"
					}
					if referenceForm == "kind" {
						ref.Kind = "calibration"
					}
					if err := s.InsertMediaRef(ctx, ref); err != nil {
						t.Fatal(err)
					}
					if err := s.InsertMediaRef(ctx, MediaRef{RefID: "expired", StreamID: "cam1", Kind: "snapshot", Path: "images/snapshots/cam1/snap_unused.jpg", ExpiresAt: old, CreatedAt: old}); err != nil {
						t.Fatal(err)
					}
					switch referenceForm {
					case "id":
						adminExec(t, s, `UPDATE calibrations SET snapshot_ref = ?`, ref.RefID)
					case "url":
						adminExec(t, s, `UPDATE calibrations SET snapshot_ref = ?`, "/api/media/"+ref.RefID)
					case "path":
						adminExec(t, s, `UPDATE calibrations SET snapshot_ref = ?`, ref.Path)
					case "segment":
						adminExec(t, s, `INSERT INTO segments (segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,created_at) VALUES ('seg','cam1',?,1,2,?,?,?)`, ref.Path, old, old+1, old)
					}
					var deleted map[string]int64
					var err error
					if automatic {
						deleted, err = s.PurgeRetentionData(ctx, time.Now().Add(-7*24*time.Hour).UnixMilli())
					} else {
						preview, previewErr := s.PreviewDatabaseCleanup(ctx, CleanupRequest{Scope: "history", RetainHours: 168})
						if previewErr != nil || preview.Counts["media_refs"] != 1 || preview.Counts["business_events"] != 0 {
							t.Fatalf("protected media appeared in preview: %+v %v", preview, previewErr)
						}
						deleted, err = s.CleanupDatabase(ctx, CleanupRequest{Scope: "history", RetainHours: 168, BeforeMS: preview.BeforeMS, Confirm: true})
					}
					if err != nil || deleted["media_refs"] != 1 {
						t.Fatalf("cleanup=%v err=%v", deleted, err)
					}
					if _, err := s.GetMediaRef(ctx, ref.RefID); err != nil {
						t.Fatalf("protected calibration/recording reference was removed: %v", err)
					}
					if attached {
						if _, err := s.GetBusinessEvent(ctx, ref.BusinessEventID); err != nil {
							t.Fatalf("owning event was removed: %v", err)
						}
					}
				})
			}
		}
	}
}

func jsonBool(value bool) string {
	if value {
		return "true"
	}
	return "false"
}
