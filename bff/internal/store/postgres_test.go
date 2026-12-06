package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/report"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

// TEST_POSTGRES_URL points at a disposable test server. Each test uses its own
// schema; existing data and the server's public schema are never modified.
func postgresStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("TEST_POSTGRES_URL is not configured")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test PostgreSQL URL")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("open test PostgreSQL")
	}
	schema := fmt.Sprintf("butler_test_%d", time.Now().UnixNano())
	if _, err := db.Exec(`CREATE SCHEMA ` + schema); err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); db.Close() })
	params := u.Query()
	params.Set("search_path", schema)
	u.RawQuery = params.Encode()
	s, err := store.OpenWithOptions(store.Options{Driver: "pgsql", DatabaseURL: u.String()}, migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestPostgresBusinessFlow(t *testing.T) {
	s := postgresStore(t)
	ctx := context.Background()
	now := time.Now().UnixMilli()
	if s.Driver() != "postgres" {
		t.Fatal(s.Driver())
	}
	cam, err := s.GetStream(ctx, "cam1")
	if err != nil || !cam.Enabled {
		t.Fatalf("seed camera: %v %v", cam, err)
	}
	if err := s.UpdateStreamMode(ctx, "cam1", "away"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertPreset(ctx, "cam1", 3, "测试预置位"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ListPresets(ctx, "cam1"); err != nil || len(list) != 1 {
		t.Fatalf("presets: %+v %v", list, err)
	}
	det := store.DetectionEventRow{EventID: "det", SessionID: "session", StreamID: "cam1", Type: "person", Confidence: .9, BBoxJSON: `{"x":0.1,"y":0.2,"w":0.3,"h":0.4}`, WallTimeMS: now, CreatedAt: now}
	if err := s.InsertDetectionEvent(ctx, det); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertDetectionEvent(ctx, det); err != nil {
		t.Fatalf("duplicate detection: %v", err)
	}
	if list, err := s.ListStreamDetectionsBetween(ctx, "cam1", "person", now-1, now+1, 0, "", 10, .5); err != nil || len(list) != 1 {
		t.Fatalf("detections: %+v %v", list, err)
	}
	be := store.BusinessEvent{ID: "be", StreamID: "cam1", EventType: "fall", Severity: "high", DedupKey: "dedup", DetectionEventIDs: []string{"det"}, Status: "open", OccurredAt: now, CreatedAt: now}
	items := []store.OutboxItem{{ID: "out", Channel: "console", PayloadJSON: `{}`, Status: "pending", CreatedAt: now}}
	if ok, err := s.InsertBusinessEventWithOutboxAndClip(ctx, be, items, true); err != nil || !ok {
		t.Fatalf("event: %v %v", ok, err)
	}
	if ok, err := s.InsertBusinessEventWithOutboxAndClip(ctx, be, items, true); err != nil || ok {
		t.Fatalf("duplicate event: %v %v", ok, err)
	}
	if rows, err := s.FetchDueOutbox(ctx, now, 20); err != nil || len(rows) != 1 {
		t.Fatalf("outbox: %+v %v", rows, err)
	}
	if ok, err := s.InsertEventSnapshotRef(ctx, store.MediaRef{RefID: "snap", BusinessEventID: "be", StreamID: "cam1", Path: "snapshots/test.jpg", CreatedAt: now}); err != nil || !ok {
		t.Fatalf("snapshot: %v %v", ok, err)
	}
	job, err := s.ClaimClipJob(ctx, now+30000, now+60000)
	if err != nil || job == nil {
		t.Fatalf("claim: %+v %v", job, err)
	}
	if ok, err := s.CompleteClipJob(ctx, job, store.MediaRef{RefID: "clip", Path: "clips/test.mp4", StartWallMS: now - 5000, EndWallMS: now + 5000, CreatedAt: now}); err != nil || !ok {
		t.Fatalf("clip: %v %v", ok, err)
	}
	event, err := s.GetBusinessEvent(ctx, "be")
	if err != nil || event.ClipURL == "" || event.SnapshotURL == "" || event.BBox == nil {
		t.Fatalf("event details: %+v %v", event, err)
	}
	if err := s.RecordFalsePositive(ctx, "cam1", "fall", "c1_1", "be"); err != nil {
		t.Fatal(err)
	}
	if n := s.CountRecentFalsePositives(ctx, "cam1", "fall", "c1_1", 0); n != 1 {
		t.Fatalf("feedback count %d", n)
	}
	if rep, err := report.NewGenerator(s, nil).Generate(ctx, time.Now().Format("2006-01-02")); err != nil || rep.TotalEvents != 1 {
		t.Fatalf("report: %+v %v", rep, err)
	}
	if counts, err := s.ClearEventsData(ctx); !errors.Is(err, store.ErrEventClearDeprecated) || counts != nil {
		t.Fatalf("deprecated clear: counts=%v err=%v", counts, err)
	}
	if event, err := s.GetBusinessEvent(ctx, "be"); err != nil || event.ClipURL == "" || event.SnapshotURL == "" {
		t.Fatalf("deprecated clear changed the event or its media: event=%+v err=%v", event, err)
	}
	if _, err := s.GetStream(ctx, "cam1"); err != nil {
		t.Fatalf("deprecated clear changed configuration: %v", err)
	}
}

func TestPostgresConcurrentCalibrationsAndClipLeases(t *testing.T) {
	s := postgresStore(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	versions := make(chan int, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cal, err := s.SaveCalibration(ctx, "cam1", 0, 640, 360, map[string]any{}, "")
			if err != nil {
				t.Error(err)
				return
			}
			versions <- cal.Version
		}()
	}
	wg.Wait()
	close(versions)
	seen := map[int]bool{}
	for version := range versions {
		if seen[version] {
			t.Errorf("duplicate version %d", version)
		}
		seen[version] = true
	}
	if len(seen) != 12 {
		t.Fatalf("saved %d calibration versions", len(seen))
	}
	be := store.BusinessEvent{ID: "lease", StreamID: "cam1", EventType: "fire", Severity: "high", DedupKey: "lease", Status: "open", OccurredAt: 1000}
	if _, err := s.InsertBusinessEventWithOutboxAndClip(ctx, be, nil, true); err != nil {
		t.Fatal(err)
	}
	jobs := make(chan *store.ClipJob, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			job, err := s.ClaimClipJob(ctx, 30000, 90000)
			if err != nil {
				t.Error(err)
			}
			if job != nil {
				jobs <- job
			}
		}()
	}
	wg.Wait()
	close(jobs)
	if len(jobs) != 1 {
		t.Fatalf("same clip leased %d times", len(jobs))
	}
}
