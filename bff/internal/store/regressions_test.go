package store

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ding-butler/mi-butler/bff/migrations"
)

func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path, migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMemoryStoresAreIsolated(t *testing.T) {
	a := openTestStore(t, ":memory:")
	b := openTestStore(t, ":memory:")
	ctx := context.Background()
	if err := a.PutSetting(ctx, "test", `{"value":1}`); err != nil {
		t.Fatal(err)
	}
	if _, err := b.GetSetting(ctx, "test"); err == nil {
		t.Fatal("independent in-memory stores shared data")
	}
}

func TestConcurrentCalibrationVersions(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "test.db"))
	ctx := context.Background()
	var wg sync.WaitGroup
	versions := make(chan int, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cal, err := s.SaveCalibration(ctx, "cam1", 1, 640, 360, map[string]any{}, "")
			if err != nil {
				t.Error(err)
				return
			}
			if cal.ID == 0 {
				t.Error("saved calibration has no ID")
			}
			versions <- cal.Version
		}()
	}
	wg.Wait()
	close(versions)
	seen := map[int]bool{}
	for v := range versions {
		if seen[v] {
			t.Errorf("duplicate version %d", v)
		}
		seen[v] = true
	}
	if len(seen) != 12 {
		t.Fatalf("saved %d distinct versions, want 12", len(seen))
	}
}

func TestBusinessEventAndOutboxRollbackTogether(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	be := BusinessEvent{ID: "be_test", StreamID: "cam1", EventType: "fire", Severity: "high", DedupKey: "unique", Status: "open"}
	items := []OutboxItem{{ID: "same", Channel: "console", Status: "pending"}, {ID: "same", Channel: "webhook", Status: "pending"}}
	if _, err := s.InsertBusinessEventWithOutbox(ctx, be, items); err == nil {
		t.Fatal("expected duplicate outbox ID failure")
	}
	for _, table := range []string{"business_events", "notification_outbox"} {
		var count int
		if err := s.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s retained partial data: count=%d err=%v", table, count, err)
		}
	}
	if inserted, err := s.InsertBusinessEventWithOutbox(ctx, be, items[:1]); err != nil || !inserted {
		t.Fatalf("retry failed: inserted=%v err=%v", inserted, err)
	}
}

func TestMediaRefsExposeActualClipMIMEType(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	for i, ext := range []string{"jpg", "mp4"} {
		id := fmt.Sprintf("be_%d", i)
		if _, err := s.InsertBusinessEvent(ctx, BusinessEvent{ID: id, StreamID: "cam1", EventType: "fire", Severity: "high", DedupKey: id, Status: "open"}); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertMediaRef(ctx, MediaRef{RefID: id, BusinessEventID: id, StreamID: "cam1", Kind: "clip", Path: "clips/test." + ext}); err != nil {
			t.Fatal(err)
		}
		be, err := s.GetBusinessEvent(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"image/jpeg", "video/mp4"}[i]
		if be.ClipMIMEType != want {
			t.Fatalf("%s clip MIME = %s, want %s", ext, be.ClipMIMEType, want)
		}
	}
}

func TestClearEventsRollsBackOnFailure(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	_, err := s.InsertBusinessEvent(ctx, BusinessEvent{ID: "be", StreamID: "cam1", EventType: "fire", Severity: "high", DedupKey: "be", Status: "open"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`DROP TABLE false_positive_feedback`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClearEventsData(ctx); err == nil {
		t.Fatal("expected clear failure")
	}
	if _, err := s.GetBusinessEvent(ctx, "be"); err != nil {
		t.Fatalf("failed clear deleted business event: %v", err)
	}
}
