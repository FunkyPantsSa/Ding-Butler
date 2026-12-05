package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestPostgresSegmentReferenceWaitsForCleanupAndDoesNotResurrectIndex(t *testing.T) {
	s := postgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO segments (segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,created_at)
		VALUES ('video','cam1','segments/cam1/video.mp4',10,20,1000,6000,1000)`); err != nil {
		t.Fatal(err)
	}
	expected := store.MediaRef{RefID: "ref_video", StreamID: "cam1", Path: "segments/cam1/video.mp4", StartWallMS: 1000, EndWallMS: 6000}
	// Exercise both first insertion and conflict reuse on the actual PostgreSQL
	// INSERT/SELECT/locking query before simulating a concurrent cleanup.
	for i := 0; i < 2; i++ {
		if ok, err := s.EnsureSegmentMediaRef(ctx, "video", expected); err != nil || !ok {
			t.Fatalf("create/reuse %d: %v %v", i, ok, err)
		}
	}
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT segment_id FROM segments WHERE segment_id = 'video' FOR UPDATE`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		ok  bool
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		ok, err := s.EnsureSegmentMediaRef(ctx, "video", expected)
		done <- outcome{ok, err}
	}()
	select {
	case result := <-done:
		t.Fatalf("reference creation passed an active cleanup row lock: %+v", result)
	case <-time.After(30 * time.Millisecond):
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM media_refs WHERE path = ?`, expected.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM segments WHERE segment_id = 'video'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.err != nil || result.ok {
			t.Fatalf("deleted segment resurrected: %+v", result)
		}
	case <-ctx.Done():
		t.Fatal("reference query did not resume after cleanup")
	}
	var count int
	if err := s.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM media_refs`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("query left orphan references: %d %v", count, err)
	}
}
