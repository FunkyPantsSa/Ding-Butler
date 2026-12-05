package store_test

import (
	"context"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestStreamAnalysisSettingsPersistAndValidate(t *testing.T) {
	s, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	cam, err := s.GetStream(ctx, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	if cam.AnalysisResolution != "original" || cam.AnalysisFPS != 0 {
		t.Fatalf("unexpected defaults: resolution=%q FPS=%d", cam.AnalysisResolution, cam.AnalysisFPS)
	}
	cam.AnalysisResolution = "480p"
	cam.AnalysisFPS = 7
	if err := s.UpsertStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetStream(ctx, cam.ID)
	if err != nil || got.AnalysisResolution != "480p" || got.AnalysisFPS != 7 {
		t.Fatalf("GetStream settings=%+v err=%v", got, err)
	}
	list, err := s.ListStreams(ctx)
	if err != nil || len(list) != 1 || list[0].AnalysisResolution != "480p" || list[0].AnalysisFPS != 7 {
		t.Fatalf("ListStreams settings=%+v err=%v", list, err)
	}
	for _, invalid := range []store.Stream{
		{ID: "bad_resolution", Name: "Bad", InternalRTSPURL: "mock://bad", AnalysisResolution: "4k"},
		{ID: "bad_fps", Name: "Bad", InternalRTSPURL: "mock://bad", AnalysisFPS: 16},
	} {
		if err := s.UpsertStream(ctx, invalid); err == nil {
			t.Fatalf("invalid analysis settings accepted: %+v", invalid)
		}
	}
}
