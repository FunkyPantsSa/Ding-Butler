package stream

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
	"github.com/redis/go-redis/v9"
)

func retentionFixture(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if err := st.PutSetting(ctx, "notifications", `{"retain_days":90}`); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		id   string
		days int
	}{{"within-policy", 30}, {"past-policy", 120}, {"recent", 1}} {
		at := time.Now().Add(-time.Duration(item.days) * 24 * time.Hour).UnixMilli()
		if err := st.InsertDetectionEvent(ctx, store.DetectionEventRow{EventID: item.id, SessionID: "test-session", StreamID: "cam1", Type: "PERSON", WallTimeMS: at, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO notification_outbox (id,business_event_id,channel,payload_json,status,created_at) VALUES (?, 'test-event', 'console', '{}', 'sent', ?)`, item.id, at); err != nil {
			t.Fatal(err)
		}
		if err := st.InsertMediaRef(ctx, store.MediaRef{RefID: item.id, StreamID: "cam1", Kind: "snapshot", Path: "snapshots/cam1/snap_" + item.id + ".jpg", ExpiresAt: at, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func assertRetentionFixture(t *testing.T, st *store.Store, wantIDs ...string) {
	t.Helper()
	wanted := make(map[string]bool)
	for _, id := range wantIDs {
		wanted[id] = true
	}
	for _, table := range []struct{ name, id string }{{"detection_events", "event_id"}, {"notification_outbox", "id"}, {"media_refs", "ref_id"}} {
		var total int
		if err := st.DB().QueryRow("SELECT COUNT(*) FROM " + table.name).Scan(&total); err != nil || total != len(wanted) {
			t.Errorf("%s rows=%d want=%d err=%v", table.name, total, len(wanted), err)
		}
		for _, id := range []string{"within-policy", "past-policy", "recent"} {
			var count int
			err := st.DB().QueryRow("SELECT COUNT(*) FROM "+table.name+" WHERE "+table.id+" = ?", id).Scan(&count)
			if err != nil || (count == 1) != wanted[id] {
				t.Errorf("%s id=%s count=%d want_present=%t err=%v", table.name, id, count, wanted[id], err)
			}
		}
	}
}

func TestRetentionReadFailureSkipsDeletionAndRecoversNinetyDayPolicy(t *testing.T) {
	st := retentionFixture(t)
	m := NewManager(st, nil, nil, nil)
	ctx := context.Background()
	if _, err := st.DB().ExecContext(ctx, `ALTER TABLE settings RENAME TO unavailable_settings`); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	m.runRetention(ctx)
	// All deletion tables remain healthy during the policy read failure. The
	// 120-day rows prove that no cleanup ran; the 30-day rows would be lost if
	// the display-only seven-day fallback were used here.
	assertRetentionFixture(t, st, "within-policy", "past-policy", "recent")
	if !strings.Contains(output.String(), "cleanup skipped stage=policy") {
		t.Fatalf("missing policy failure log: %s", output.String())
	}
	if _, err := st.DB().ExecContext(ctx, `ALTER TABLE unavailable_settings RENAME TO settings`); err != nil {
		t.Fatal(err)
	}
	if days, err := st.RetentionDaysStrict(ctx); err != nil || days != 90 {
		t.Fatalf("original policy not restored: days=%d err=%v", days, err)
	}
	m.runRetention(ctx)
	assertRetentionFixture(t, st, "within-policy", "recent")
}

func TestRetentionInvalidPolicySkipsDeletionAndRedactsSettings(t *testing.T) {
	for _, raw := range []string{
		"{", "null", `{}`, `{"retain_days":null}`, `{"retain_days":0}`,
		`{"retain_days":-1}`, `{"retain_days":3651}`, `{"retain_days":1.5}`,
		`{"retain_days":"90"}`, `{"retain_days":true}`,
		`{"retain_days":"test-private-policy","webhook_url":"https://example.test/test-private-token"}`,
	} {
		t.Run(raw, func(t *testing.T) {
			st := retentionFixture(t)
			if err := st.PutSetting(context.Background(), "notifications", raw); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&output)
			defer log.SetOutput(previous)
			NewManager(st, nil, nil, nil).runRetention(context.Background())
			assertRetentionFixture(t, st, "within-policy", "past-policy", "recent")
			if logs := output.String(); !strings.Contains(logs, "cleanup skipped stage=policy") || strings.Contains(logs, "test-private") || strings.Contains(logs, "https://") {
				t.Fatalf("expected redacted policy failure: %s", logs)
			}
		})
	}
}

func TestRetentionMissingSettingUsesDefault(t *testing.T) {
	st := retentionFixture(t)
	if _, err := st.DB().Exec(`DELETE FROM settings WHERE key = 'notifications'`); err != nil {
		t.Fatal(err)
	}
	NewManager(st, nil, nil, nil).runRetention(context.Background())
	assertRetentionFixture(t, st, "recent")
}

type retentionLockHook struct{ process redis.ProcessHook }

func (h retentionLockHook) DialHook(next redis.DialHook) redis.DialHook     { return next }
func (h retentionLockHook) ProcessHook(redis.ProcessHook) redis.ProcessHook { return h.process }
func (h retentionLockHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func retentionRedisStub(t *testing.T, process redis.ProcessHook) *redis.Client {
	t.Helper()
	// The process hook intercepts every command; no network connection occurs.
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
	rdb.AddHook(retentionLockHook{process: process})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

func TestRetentionRedisLockFailureSkipsDeletionAndRedactsError(t *testing.T) {
	st := retentionFixture(t)
	calls := 0
	rdb := retentionRedisStub(t, func(_ context.Context, cmd redis.Cmder) error {
		calls++
		if cmd.Name() != "set" {
			t.Fatalf("unexpected Redis command: %s", cmd.Name())
		}
		return errors.New("redis://test-user:test-private-password@localhost/0?token=test-private-token")
	})
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	NewManager(st, rdb, nil, nil).runRetention(context.Background())
	assertRetentionFixture(t, st, "within-policy", "past-policy", "recent")
	if calls != 1 {
		t.Fatalf("lock attempts=%d, want 1", calls)
	}
	if logs := output.String(); !strings.Contains(logs, "operation=retention_lock") || !strings.Contains(logs, "status=failed") || strings.Contains(logs, "test-private") || strings.Contains(logs, "redis://") {
		t.Fatalf("expected redacted lock failure: %s", logs)
	}
}

func TestRetentionUnavailableLockSkipsDeletion(t *testing.T) {
	st := retentionFixture(t)
	rdb := retentionRedisStub(t, func(_ context.Context, cmd redis.Cmder) error {
		result, ok := cmd.(*redis.BoolCmd)
		if !ok {
			t.Fatalf("unexpected Redis command type: %T", cmd)
		}
		result.SetVal(false)
		return nil
	})
	NewManager(st, rdb, nil, nil).runRetention(context.Background())
	assertRetentionFixture(t, st, "within-policy", "past-policy", "recent")
}

func TestRetentionRoundBoundsContextAndHonorsEarlierCancellation(t *testing.T) {
	st := retentionFixture(t)
	calls := 0
	rdb := retentionRedisStub(t, func(ctx context.Context, _ redis.Cmder) error {
		calls++
		deadline, ok := ctx.Deadline()
		if remaining := time.Until(deadline); !ok || remaining <= 0 || remaining > retentionCleanupTimeout {
			t.Fatalf("unbounded retention context: has_deadline=%t deadline=%v", ok, deadline)
		}
		return errors.New("test lock failure")
	})
	NewManager(st, rdb, nil, nil).runRetention(context.Background())
	if calls != 1 {
		t.Fatalf("bounded round lock attempts=%d, want 1", calls)
	}
	assertRetentionFixture(t, st, "within-policy", "past-policy", "recent")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	NewManager(st, rdb, nil, nil).runRetention(ctx)
	if calls != 1 {
		t.Fatal("cancelled retention round still tried to acquire the lock")
	}
}
