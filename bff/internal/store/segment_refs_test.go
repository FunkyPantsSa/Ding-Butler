package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func segmentRefFixture(t *testing.T, s *Store) MediaRef {
	t.Helper()
	adminExec(t, s, `INSERT INTO segments (segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,created_at)
		VALUES ('video','cam1','segments/cam1/video.mp4',10,20,1000,6000,1000)`)
	return MediaRef{RefID: "ref_video", StreamID: "cam1", Path: "segments/cam1/video.mp4", StartWallMS: 1000, EndWallMS: 6000, CreatedAt: 42}
}

func TestSegmentMediaReferenceRequiresCurrentIndexAndReusesOnlyMatchingRefs(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	expected := segmentRefFixture(t, s)
	if ok, err := s.EnsureSegmentMediaRef(ctx, "missing", expected); err != nil || ok {
		t.Fatalf("missing segment created a ref: %v %v", ok, err)
	}
	for _, field := range []string{"stream", "path", "time"} {
		stale := expected
		switch field {
		case "stream":
			stale.StreamID = "other"
		case "path":
			stale.Path = "segments/cam1/replaced.mp4"
		case "time":
			stale.EndWallMS++
		}
		if ok, err := s.EnsureSegmentMediaRef(ctx, "video", stale); err != nil || ok {
			t.Fatalf("stale %s created a ref: %v %v", field, ok, err)
		}
	}
	for i := 0; i < 2; i++ {
		if ok, err := s.EnsureSegmentMediaRef(ctx, "video", expected); err != nil || !ok {
			t.Fatalf("query %d could not create/reuse ref: %v %v", i, ok, err)
		}
		expected.CreatedAt++
	}
	ref, err := s.GetMediaRef(ctx, expected.RefID)
	if err != nil || ref.StartPTS != 10 || ref.EndPTS != 20 || ref.StartWallMS != 1000 || ref.EndWallMS != 6000 || ref.CreatedAt != 42 || ref.Kind != "segment" || ref.BusinessEventID != "" {
		t.Fatalf("reference did not preserve authoritative metadata: %+v %v", ref, err)
	}
	adminExec(t, s, `DELETE FROM media_refs WHERE ref_id = 'ref_video'; DELETE FROM segments WHERE segment_id = 'video'`)
	if ok, err := s.EnsureSegmentMediaRef(ctx, "video", expected); err != nil || ok || adminCount(t, s, "media_refs") != 0 {
		t.Fatalf("stale reply recreated an orphan after cleanup: %v %v", ok, err)
	}
}

func TestSegmentMediaReferenceDoesNotOverwriteOtherMedia(t *testing.T) {
	for _, change := range []string{"kind", "event", "path", "stream"} {
		t.Run(change, func(t *testing.T) {
			s := openTestStore(t, ":memory:")
			expected := segmentRefFixture(t, s)
			prior := expected
			prior.Kind = "segment"
			switch change {
			case "kind":
				prior.Kind = "calibration"
			case "event":
				prior.BusinessEventID = "alert"
			case "path":
				prior.Path = "segments/cam1/other.mp4"
			case "stream":
				prior.StreamID = "other"
			}
			if err := s.InsertMediaRef(context.Background(), prior); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.EnsureSegmentMediaRef(context.Background(), "video", expected); err != nil || ok {
				t.Fatalf("unrelated reference was reused: %v %v", ok, err)
			}
			stored, err := s.GetMediaRef(context.Background(), prior.RefID)
			if err != nil || stored.Kind != prior.Kind || stored.BusinessEventID != prior.BusinessEventID || stored.Path != prior.Path || stored.StreamID != prior.StreamID {
				t.Fatalf("unrelated reference changed: %+v %v", stored, err)
			}
		})
	}
}

func TestSegmentMediaReferenceWaitsForSQLiteCleanupWriter(t *testing.T) {
	file := filepath.Join(t.TempDir(), "business.db")
	cleaner := openTestStore(t, file)
	reader := openTestStore(t, file)
	expected := segmentRefFixture(t, cleaner)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := cleaner.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE segments SET path = path WHERE segment_id = 'video'`); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		ok  bool
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		ok, err := reader.EnsureSegmentMediaRef(ctx, "video", expected)
		done <- outcome{ok, err}
	}()
	select {
	case result := <-done:
		t.Fatalf("reference creation passed an active cleanup writer: %+v", result)
	case <-time.After(30 * time.Millisecond):
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM media_refs WHERE path = ?; DELETE FROM segments WHERE segment_id = 'video'`, expected.Path); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.err != nil || result.ok || adminCount(t, cleaner, "media_refs") != 0 {
			t.Fatalf("cleanup/query race left an orphan ref: %+v", result)
		}
	case <-ctx.Done():
		t.Fatal("reference query did not resume after cleanup")
	}
}
