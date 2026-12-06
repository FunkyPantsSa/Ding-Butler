package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ding-butler/mi-butler/bff/migrations"
)

func seedClipJob(t *testing.T, s *Store) BusinessEvent {
	t.Helper()
	be := BusinessEvent{ID: "be_clip", StreamID: "cam1", EventType: "fire", Severity: "high", DedupKey: "clip", Status: "open", OccurredAt: 1000}
	if inserted, err := s.InsertBusinessEventWithOutboxAndClip(context.Background(), be, nil, true); err != nil || !inserted {
		t.Fatalf("seed clip job: inserted=%v err=%v", inserted, err)
	}
	return be
}

func TestClipJobsRecoverAfterReopenAndOnlyOneWorkerClaimsEachLease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clips.db")
	s, err := Open(path, migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	seedClipJob(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path)
	ctx := context.Background()
	job, err := s.ClaimClipJob(ctx, 26000, 126000)
	if err != nil || job == nil || job.Attempts != 1 {
		t.Fatalf("recovered job=%+v err=%v", job, err)
	}
	other, err := s.ClaimClipJob(ctx, 26000, 126000)
	if err != nil || other != nil {
		t.Fatalf("another worker claimed active lease: job=%+v err=%v", other, err)
	}
	recovered, err := s.ClaimClipJob(ctx, 126001, 226001)
	if err != nil || recovered == nil || recovered.Attempts != 2 {
		t.Fatalf("expired lease not recovered: job=%+v err=%v", recovered, err)
	}
}

func TestFailClipJobPreservesAttemptsAndStopsClaims(t *testing.T) {
	s := openTestStore(t, ":memory:")
	be := seedClipJob(t, s)
	ctx := context.Background()
	job, err := s.ClaimClipJob(ctx, 26000, 126000)
	if err != nil || job == nil {
		t.Fatalf("claim job: job=%+v err=%v", job, err)
	}
	const cause = "recordings do not cover the requested event window"
	if err := s.FailClipJob(ctx, job, cause); err != nil {
		t.Fatal(err)
	}
	var status, lastError string
	var attempts int
	if err := s.DB().QueryRow(`SELECT status, attempts, last_error FROM event_clip_jobs WHERE business_event_id = ?`, be.ID).
		Scan(&status, &attempts, &lastError); err != nil || status != "failed" || attempts != 1 || lastError != cause {
		t.Fatalf("failed job: status=%s attempts=%d cause=%q err=%v", status, attempts, lastError, err)
	}
	if next, err := s.ClaimClipJob(ctx, 126001, 226001); err != nil || next != nil {
		t.Fatalf("terminal job reclaimed: job=%+v err=%v", next, err)
	}
	if event, err := s.GetBusinessEvent(ctx, be.ID); err != nil || event.ClipStatus != "failed" {
		t.Fatalf("event lost terminal status: event=%+v err=%v", event, err)
	}
}

func TestClipJobAndAlertRollbackTogether(t *testing.T) {
	s := openTestStore(t, ":memory:")
	if _, err := s.DB().Exec(`CREATE TRIGGER fail_clip_job BEFORE INSERT ON event_clip_jobs BEGIN SELECT RAISE(ABORT,'temporary job error'); END`); err != nil {
		t.Fatal(err)
	}
	be := BusinessEvent{ID: "be_clip", StreamID: "cam1", DedupKey: "clip"}
	if _, err := s.InsertBusinessEventWithOutboxAndClip(context.Background(), be, []OutboxItem{{ID: "out", Channel: "console"}}, true); err == nil {
		t.Fatal("expected clip job insertion failure")
	}
	for _, table := range []string{"business_events", "notification_outbox", "event_clip_jobs"} {
		var n int
		if err := s.DB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s retained partial state: n=%d err=%v", table, n, err)
		}
	}
}

func TestDeletedEventsAndCamerasCannotRegainInFlightMedia(t *testing.T) {
	for _, action := range []string{"history_cleanup", "delete_stream"} {
		t.Run(action, func(t *testing.T) {
			s := openTestStore(t, ":memory:")
			be := seedClipJob(t, s)
			ctx := context.Background()
			job, err := s.ClaimClipJob(ctx, 26000, 126000)
			if err != nil || job == nil {
				t.Fatal(err)
			}
			if action == "history_cleanup" {
				// A late response must not restore an alert after its work became
				// terminal and protected history cleanup removed the alert.
				if err := s.FailClipJob(ctx, job, "test terminal work"); err != nil {
					t.Fatal(err)
				}
				if err := s.UpdateBusinessEventStatus(ctx, be.ID, "acked"); err != nil {
					t.Fatal(err)
				}
				request := CleanupRequest{Scope: "history", RetainHours: 1}
				preview, err := s.PreviewDatabaseCleanup(ctx, request)
				if err != nil {
					t.Fatal(err)
				}
				request.BeforeMS, request.Confirm = preview.BeforeMS, true
				if deleted, err := s.CleanupDatabase(ctx, request); err != nil || deleted["business_events"] != 1 {
					t.Fatalf("history cleanup: deleted=%v err=%v", deleted, err)
				}
			} else if err := s.DeleteStream(ctx, "cam1"); err != nil {
				t.Fatal(err)
			}
			if attached, err := s.CompleteClipJob(ctx, job, MediaRef{RefID: "ref_clip", Path: "videos/clips/test.mp4"}); err != nil || attached {
				t.Fatalf("deleted data regained clip: attached=%v err=%v", attached, err)
			}
			if attached, err := s.InsertEventSnapshotRef(ctx, MediaRef{RefID: "ref_snap", BusinessEventID: be.ID, StreamID: "cam1", Path: "images/test.jpg"}); err != nil || attached {
				t.Fatalf("deleted data regained snapshot: attached=%v err=%v", attached, err)
			}
			for _, table := range []string{"event_clip_jobs", "media_refs"} {
				var n int
				if err := s.DB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
					t.Fatalf("%s retained data: n=%d err=%v", table, n, err)
				}
			}
		})
	}
}
