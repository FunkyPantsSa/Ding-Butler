package httpapi

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestAlertSettingsDefaultPartialUpdateAndValidation(t *testing.T) {
	h, _, _, _, cleanup := setupTestRouter(t)
	defer cleanup()

	got := confidenceRequest(t, h, http.MethodGet, "/api/settings/alerts", "", http.StatusOK)
	rules, ok := got["rules"].(map[string]any)
	if !ok {
		t.Fatalf("GET alert settings has no rules map: %+v", got)
	}
	if _, ok := rules["intrusion_away"]; !ok {
		t.Fatalf("default settings do not include away-mode intrusion: %+v", rules)
	}
	if rules["cry"].(map[string]any)["cooldown_seconds"] != float64(120) {
		t.Fatalf("unexpected default cry rule: %+v", rules["cry"])
	}

	confidenceRequest(t, h, http.MethodPut, "/api/settings/alerts",
		`{"rules":{"cry":{"severity":"low","cooldown_seconds":15}}}`, http.StatusOK)
	got = confidenceRequest(t, h, http.MethodGet, "/api/settings/alerts", "", http.StatusOK)
	rules = got["rules"].(map[string]any)
	cry := rules["cry"].(map[string]any)
	if cry["severity"] != "low" || cry["cooldown_seconds"] != float64(15) || cry["enabled"] != true {
		t.Fatalf("partial update did not merge with defaults: %+v", cry)
	}
	if rules["fire"].(map[string]any)["min_hits"] != float64(2) {
		t.Fatalf("partial update changed unrelated rule: %+v", rules["fire"])
	}

	for _, body := range []string{
		`{"rules":{"unknown":{"enabled":false}}}`,
		`{"rules":{"cry":{"severity":"urgent"}}}`,
		`{"rules":{"cry":{"cooldown_seconds":0}}}`,
		`{"rules":{"fire":{"window_seconds":0}}}`,
		`{"rules":{"cry":null}}`,
	} {
		confidenceRequest(t, h, http.MethodPut, "/api/settings/alerts", body, http.StatusBadRequest)
	}
	got = confidenceRequest(t, h, http.MethodGet, "/api/settings/alerts", "", http.StatusOK)
	if got["rules"].(map[string]any)["cry"].(map[string]any)["cooldown_seconds"] != float64(15) {
		t.Fatal("invalid update overwrote the last valid rule settings")
	}
}

func TestAlertSettingsApplySeverityEnabledCooldownAndFireWindow(t *testing.T) {
	h, cons, st, rdb, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()

	confidenceRequest(t, h, http.MethodPut, "/api/settings/alerts",
		`{"rules":{"cry":{"severity":"low","cooldown_seconds":15}}}`, http.StatusOK)
	sendConfidenceDetection(t, cons, rdb, "configured_cry", "CRY", 0.8)
	alerts, err := st.ListBusinessEvents(ctx, "cam1", "cry", 0, 0, 100)
	if err != nil || len(alerts) != 1 || alerts[0].Severity != "low" {
		t.Fatalf("configured cry severity not applied: alerts=%+v error=%v", alerts, err)
	}
	if ttl := rdb.TTL(ctx, "rules:cooldown:cry:cam1:15").Val(); ttl <= 0 || ttl > 15*time.Second {
		t.Fatalf("configured cooldown not applied: ttl=%s", ttl)
	}

	confidenceRequest(t, h, http.MethodPut, "/api/settings/alerts",
		`{"rules":{"cry":{"enabled":false}}}`, http.StatusOK)
	sendConfidenceDetection(t, cons, rdb, "disabled_cry", "CRY", 0.8)
	alerts, err = st.ListBusinessEvents(ctx, "cam1", "cry", 0, 0, 100)
	if err != nil || len(alerts) != 1 {
		t.Fatalf("disabled rule emitted a second alert: alerts=%+v error=%v", alerts, err)
	}

	confidenceRequest(t, h, http.MethodPut, "/api/settings/alerts",
		`{"rules":{"fire":{"window_seconds":5,"min_hits":1,"severity":"low"}}}`, http.StatusOK)
	sendConfidenceDetection(t, cons, rdb, "configured_fire", "FIRE", 0.8)
	alerts, err = st.ListBusinessEvents(ctx, "cam1", "fire", 0, 0, 100)
	if err != nil || len(alerts) != 1 || alerts[0].Severity != "low" {
		t.Fatalf("configured fire window/threshold/severity not applied: alerts=%+v error=%v", alerts, err)
	}
}
