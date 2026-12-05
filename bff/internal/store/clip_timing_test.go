package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestLegacyClipWindowIsNotAnActualVideoInterval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacySchema := strings.ReplaceAll(strings.ReplaceAll(migrations.Schema, "  start_wall_ms INTEGER,\n", ""), "  end_wall_ms INTEGER,\n", "")
	s, err := Open(path, legacySchema)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	be := seedClipJob(t, s)
	if err := s.InsertMediaRef(ctx, MediaRef{RefID: "legacy_clip", BusinessEventID: be.ID, StreamID: "cam1", Kind: "clip", Path: "legacy.mp4", StartPTS: 500, EndPTS: 1500}); err != nil {
		t.Fatal(err)
	}
	// Simulate an older database before the new timing columns existed.
	for _, column := range []string{"start_wall_ms", "end_wall_ms"} {
		if _, err := s.DB().Exec(`ALTER TABLE media_refs DROP COLUMN ` + column); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path)
	event, err := s.GetBusinessEvent(ctx, be.ID)
	if err != nil || event.ClipURL == "" {
		t.Fatalf("legacy clip unavailable after migration: %+v, %v", event, err)
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "clip_start_wall_ms") || strings.Contains(string(raw), "clip_end_wall_ms") {
		t.Fatalf("legacy requested interval presented as exact: %s", raw)
	}
	// New archives retain their real interval after reopening the database.
	job, err := s.ClaimClipJob(ctx, 26000, 126000)
	if err != nil || job == nil {
		t.Fatalf("claim clip: %+v, %v", job, err)
	}
	ref := MediaRef{RefID: "legacy_clip", Path: "exact.mp4", StartWallMS: 750, EndWallMS: 2000}
	if attached, err := s.CompleteClipJob(ctx, job, ref); err != nil || !attached {
		t.Fatalf("attach exact clip: %v, %v", attached, err)
	}
	stored, err := s.GetMediaRef(ctx, ref.RefID)
	if err != nil || stored.StartWallMS != 750 || stored.EndWallMS != 2000 {
		t.Fatalf("actual interval not persisted: %+v, %v", stored, err)
	}
	event, err = s.GetBusinessEvent(ctx, be.ID)
	if err != nil || event.ClipStartWallMS != 750 || event.ClipEndWallMS != 2000 {
		t.Fatalf("actual interval not attached to event: %+v, %v", event, err)
	}
}
