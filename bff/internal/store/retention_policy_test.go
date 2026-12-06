package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestRetentionDaysStrictDefaultsOnlyForMissingSetting(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	for _, days := range []int{1, 90, 3650} {
		if err := s.PutSetting(ctx, "notifications", `{"retain_days":`+jsonInt(days)+`,"channels":["console"]}`); err != nil {
			t.Fatal(err)
		}
		if got, err := s.RetentionDaysStrict(ctx); err != nil || got != days {
			t.Fatalf("valid policy %d: days=%d err=%v", days, got, err)
		}
		if got := s.RetentionDays(ctx); got != days {
			t.Fatalf("display policy changed: days=%d want=%d", got, days)
		}
	}
	if _, err := s.DB().ExecContext(ctx, `DELETE FROM settings WHERE key = 'notifications'`); err != nil {
		t.Fatal(err)
	}
	if got, err := s.RetentionDaysStrict(ctx); err != nil || got != 7 {
		t.Fatalf("absent policy default: days=%d err=%v", got, err)
	}
	if got := s.RetentionDays(ctx); got != 7 {
		t.Fatalf("absent display policy: days=%d", got)
	}
}

func TestRetentionDaysStrictRejectsInvalidSettingsWithoutChangingDisplayFallback(t *testing.T) {
	for _, raw := range []string{
		"", "{", "null", "[]", "7", `"7"`, `{}`,
		`{"retain_days":null}`, `{"retain_days":0}`, `{"retain_days":-1}`,
		`{"retain_days":3651}`, `{"retain_days":1.5}`, `{"retain_days":"90"}`,
		`{"retain_days":true}`, `{"retain_days":7} {}`,
		`{"retain_days":"test-private-policy","webhook_url":"https://example.test/test-private-token"}`,
	} {
		t.Run(raw, func(t *testing.T) {
			s := openTestStore(t, ":memory:")
			ctx := context.Background()
			if err := s.PutSetting(ctx, "notifications", raw); err != nil {
				t.Fatal(err)
			}
			got, err := s.RetentionDaysStrict(ctx)
			if !errors.Is(err, ErrRetentionPolicy) || got != 0 {
				t.Fatalf("invalid policy must stop automatic retention: days=%d err=%v", got, err)
			}
			if strings.Contains(err.Error(), "test-private") || strings.Contains(err.Error(), "https://") {
				t.Fatal("invalid policy error contains notification settings")
			}
			if got := s.RetentionDays(ctx); got != 7 {
				t.Fatalf("display fallback changed: days=%d", got)
			}
		})
	}
}

func TestRetentionDaysStrictReadFailureCannotReplaceNinetyDayPolicyWithSeven(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	if err := s.PutSetting(ctx, "notifications", `{"retain_days":90}`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx, `ALTER TABLE settings RENAME TO unavailable_settings`); err != nil {
		t.Fatal(err)
	}
	if got, err := s.RetentionDaysStrict(ctx); err == nil || errors.Is(err, ErrRetentionPolicy) || got != 0 {
		t.Fatalf("SQL read failure must not become a default: days=%d err=%v", got, err)
	}
	if got := s.RetentionDays(ctx); got != 7 {
		t.Fatalf("display-only fallback changed during outage: days=%d", got)
	}
	if _, err := s.DB().ExecContext(ctx, `ALTER TABLE unavailable_settings RENAME TO settings`); err != nil {
		t.Fatal(err)
	}
	if got, err := s.RetentionDaysStrict(ctx); err != nil || got != 90 {
		t.Fatalf("stored policy did not recover: days=%d err=%v", got, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := s.RetentionDaysStrict(cancelled); !errors.Is(err, context.Canceled) || got != 0 {
		t.Fatalf("cancelled read must not become a default: days=%d err=%v", got, err)
	}
}
