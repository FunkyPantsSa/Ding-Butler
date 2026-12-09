package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func customRuleJSON(zone string) string {
	return fmt.Sprintf(`{"schema_version":1,"name":"猫咪进入阳台","enabled":true,"scope":{"stream_ids":["cam1"]},"when":{"event":"zone.entered","entity":{"capability":"PET","attributes":{"species":"cat"}},"zone_id":%q,"confirmation":{"inside_hits":2,"outside_hits":2,"lost_grace_ms":2000,"max_observation_gap_ms":2000}},"then":{"event_type":"zone_enter","severity":"medium","channels":"inherit","deduplication":"once_per_visit","cooldown_seconds":0}}`, zone)
}
func testCalibrationZone(t *testing.T, h http.Handler) string {
	t.Helper()
	response := confidenceRequest(t, h, http.MethodPut, "/api/streams/cam1/calibration", `{"polygons":{"custom_zones_balcony":[{"name":"阳台","points":[[0,0],[0.5,0],[0.5,1],[0,1]]}]}}`, 200)
	return response["polygons"].(map[string]any)["custom_zones_balcony"].([]any)[0].(map[string]any)["id"].(string)
}
func TestCustomRuleCRUDRevisionAndReferencedZoneProtection(t *testing.T) {
	h, _, _, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	zone := testCalibrationZone(t, h)
	definition := customRuleJSON(zone)
	created := confidenceRequest(t, h, http.MethodPost, "/api/alert-rules", `{"definition":`+definition+`}`, 201)
	id := created["id"].(string)
	if created["revision"] != float64(1) || created["summary"] == "" {
		t.Fatalf("missing version/summary: %v", created)
	}
	listed := confidenceRequest(t, h, http.MethodGet, "/api/alert-rules", "", 200)
	if len(listed["rules"].([]any)) != 19 {
		t.Fatalf("builtins and new rule missing: %v", listed)
	}
	confidenceRequest(t, h, http.MethodPut, "/api/streams/cam1/calibration", `{"polygons":{}}`, 409)
	updated := confidenceRequest(t, h, http.MethodPut, "/api/alert-rules/"+id, `{"definition":`+strings.Replace(definition, `"enabled":true`, `"enabled":false`, 1)+`,"revision":1}`, 200)
	if updated["revision"] != float64(2) {
		t.Fatal("revision did not advance")
	}
	conflict := confidenceRequest(t, h, http.MethodPut, "/api/alert-rules/"+id, `{"definition":`+definition+`,"revision":1}`, 409)
	if conflict["code"] != "revision_conflict" {
		t.Fatalf("missing conflict code: %v", conflict)
	}
	confidenceRequest(t, h, http.MethodPut, "/api/streams/cam1/calibration", `{"polygons":{}}`, 200)
	confidenceRequest(t, h, http.MethodDelete, "/api/alert-rules/"+id+"?revision=2", "", 200)
	confidenceRequest(t, h, http.MethodGet, "/api/alert-rules/"+id, "", 404)
}
func TestCustomRuleValidationStrictFieldsCameraZoneAndAudio(t *testing.T) {
	h, _, _, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	zone := testCalibrationZone(t, h)
	definition := customRuleJSON(zone)
	valid := confidenceRequest(t, h, http.MethodPost, "/api/alert-rules/validate", `{"definition":`+definition+`}`, 200)
	if valid["valid"] != true {
		t.Fatalf("valid rejected: %v", valid)
	}
	cases := []string{
		strings.Replace(definition, `"enabled":true`, `"enabled":null`, 1),
		strings.Replace(definition, `"enabled":true,`, ``, 1),
		strings.Replace(definition, `"cooldown_seconds":0`, `"cooldown_seconds":null`, 1),
		strings.Replace(definition, `"cam1"`, `"missing"`, 1),
		strings.Replace(definition, zone, "zone_missing", 1),
		strings.Replace(definition, `"PET"`, `"SCREAM"`, 1),
		strings.Replace(definition, `"zone.entered"`, `"execute.script"`, 1),
		strings.Replace(definition, `"when":{`, `"when":{"confidence_threshold":0.1,`, 1),
	}
	for _, def := range cases {
		result := confidenceRequest(t, h, http.MethodPost, "/api/alert-rules/validate", `{"definition":`+def+`}`, 200)
		if result["valid"] != false || len(result["errors"].([]any)) == 0 {
			t.Fatalf("invalid accepted: %v", result)
		}
	}
	confidenceRequest(t, h, http.MethodPost, "/api/alert-rules", `{"definition":`+strings.Replace(definition, `"name":`, `"arbitrary_script":"evil","name":`, 1)+`}`, 400)
	confidenceRequest(t, h, http.MethodPost, "/api/alert-rules", `{"definition":`+definition+`,"unexpected":true}`, 400)
	confidenceRequest(t, h, http.MethodPost, "/api/alert-rules", `{"definition":`+definition+`} {}`, 400)
}
func TestCapabilitiesUseLoadedEnabledAndLiveSourceStatus(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	var audioReady atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sessions":{"cam1":{"status":"running","has_frame":true,"last_frame_age_sec":0.2,"enabled_detectors":["person","pet","pose","fire","smoke","audio"],"loaded_detectors":["person","pet","fire_smoke","audio"],"audio_listener_active":true,"audio_source_available":%t}}}`, audioReady.Load())
	}))
	defer upstream.Close()
	h := &Handler{st: st, cfg: config.Config{AnalyzerHTTP: upstream.URL}}
	request := httptest.NewRequest(http.MethodGet, "/api/alert-capabilities?stream_id=cam1", nil)
	response := httptest.NewRecorder()
	h.handleAlertCapabilities(response, request)
	var catalog struct {
		Capabilities []alertCapability `json:"capabilities"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, cap := range catalog.Capabilities {
		states[cap.ID] = cap.Status
	}
	if states["PET"] != "available" || states["POSE"] != "model_missing" || states["SCREAM"] != "source_unavailable" {
		t.Fatalf("incorrect runtime states: %v", states)
	}
	audioReady.Store(true)
	response = httptest.NewRecorder()
	h.handleAlertCapabilities(response, request)
	_ = json.Unmarshal(response.Body.Bytes(), &catalog)
	for _, cap := range catalog.Capabilities {
		if cap.ID == "SCREAM" && cap.Status != "available" {
			t.Fatalf("decoded audio source reported %v", cap)
		}
	}
	if err := st.PutSetting(context.Background(), "notifications", `{"enabled_detectors":[]}`); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	h.handleAlertCapabilities(response, request)
	_ = json.Unmarshal(response.Body.Bytes(), &catalog)
	for _, cap := range catalog.Capabilities {
		if cap.Status != "disabled" {
			t.Fatalf("disabled reported as %v", cap)
		}
	}
}
func TestZoneTypesStoredAndUsedTypeCannotBeDeleted(t *testing.T) {
	h, _, _, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	response := confidenceRequest(t, h, http.MethodGet, "/api/settings/zone-types", "", 200)
	types := response["types"].([]any)
	types = append(types, map[string]any{"key": "custom_zones_balcony", "label": "阳台区域", "builtin": false})
	body, _ := json.Marshal(map[string]any{"types": types})
	confidenceRequest(t, h, http.MethodPut, "/api/settings/zone-types", string(body), 200)
	_ = testCalibrationZone(t, h)
	body, _ = json.Marshal(map[string]any{"types": types[:len(types)-1]})
	confidenceRequest(t, h, http.MethodPut, "/api/settings/zone-types", string(body), 409)
}
func TestRuleSimulationIsBoundedAndDoesNotMaterialize(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	zone := testCalibrationZone(t, h)
	created := confidenceRequest(t, h, http.MethodPost, "/api/alert-rules", `{"definition":`+customRuleJSON(zone)+`}`, 201)
	id := created["id"].(string)
	now := time.Now().UnixMilli()
	result := confidenceRequest(t, h, http.MethodPost, "/api/alert-rules/"+id+"/simulate", fmt.Sprintf(`{"from":%d,"to":%d}`, now-60000, now), 200)
	if result["history_incomplete"] != true || result["observation_count"] != float64(0) {
		t.Fatalf("incorrect incomplete history: %v", result)
	}
	events, err := st.ListBusinessEvents(context.Background(), "cam1", "", 0, 0, 100)
	if err != nil || len(events) != 0 {
		t.Fatalf("simulation wrote alerts: %v %v", events, err)
	}
	confidenceRequest(t, h, http.MethodPost, "/api/alert-rules/"+id+"/simulate", fmt.Sprintf(`{"from":%d,"to":%d}`, now-60000, now), 429)
}

func TestBuiltinZoneRuntimeRequiresConfiguredAndCurrentGeometry(t *testing.T) {
	_, _, st, rdb, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	ctx := context.Background()
	if _, err := st.SaveCalibration(ctx, "cam1", 0, 640, 360, map[string]any{}, ""); err != nil {
		t.Fatal(err)
	}
	item, err := rules.GetRule(ctx, st, "builtin_cat_zone")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{st: st, rdb: rdb}
	catalog := []alertCapability{{ID: "PET", Streams: []capabilityState{{StreamID: "cam1", Status: "available"}}}}
	status, _ := h.ruleRuntime(ctx, item.Definition, catalog)
	if status != "zone_missing" {
		t.Fatalf("unconfigured builtin reported %s", status)
	}
	var polygons map[string]any
	_ = json.Unmarshal([]byte(`{"danger_zones":[{"name":"阳台","points":[[0,0],[1,0],[1,1]]}]}`), &polygons)
	if _, err := st.SaveCalibration(ctx, "cam1", 0, 640, 360, polygons, ""); err != nil {
		t.Fatal(err)
	}
	status, _ = h.ruleRuntime(ctx, item.Definition, catalog)
	if status != "available" {
		t.Fatalf("configured builtin reported %s", status)
	}
	if err := rdb.Set(ctx, "stream:calibration:stale:cam1", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	status, _ = h.ruleRuntime(ctx, item.Definition, catalog)
	if status != "calibration_stale" {
		t.Fatalf("stale builtin reported %s", status)
	}
	if _, err := st.DB().Exec(`DROP TABLE rule_runtime_state`); err != nil {
		t.Fatal(err)
	}
	status, _ = h.ruleRuntime(ctx, item.Definition, catalog)
	if status != "state_unavailable" {
		t.Fatalf("failed runtime storage reported %s", status)
	}
}

func TestLegacyAlertSettingsStorageFailureIsVisible(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	confidenceRequest(t, h, http.MethodGet, "/api/settings/alerts", "", 200)
	if _, err := st.DB().Exec(`DROP TABLE alert_rules`); err != nil {
		t.Fatal(err)
	}
	confidenceRequest(t, h, http.MethodGet, "/api/settings/alerts", "", 503)
	confidenceRequest(t, h, http.MethodPut, "/api/settings/alerts", `{"rules":{"cry":{"enabled":false}}}`, 503)
}

func TestCustomRuleEndpointsRequireLoginAndRejectCrossOriginWrites(t *testing.T) {
	_, _, st, rdb, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	manager := auth.New("sec", "live", "admin", "mibutler", false)
	h := NewRouter(config.Config{}, st, rdb, manager, nil, nil, nil, nil, nil, nil)
	for _, path := range []string{"/api/alert-capabilities", "/api/alert-rules", "/api/settings/zone-types"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		h.ServeHTTP(response, req)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("private %s returned %d: %s", path, response.Code, response.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/alert-rules", strings.NewReader(`{}`))
	req.Header.Set("Origin", "https://untrusted.example")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, req)
	if response.Code != http.StatusForbidden {
		t.Fatalf("cross-origin rule write returned %d", response.Code)
	}
}

func TestUnsavedDisabledDraftEvaluatesWithoutWriting(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	ctx := context.Background()
	now := time.Now().UnixMilli()
	for i := 0; i < 4; i++ {
		if err := st.InsertDetectionEvent(ctx, store.DetectionEventRow{EventID: fmt.Sprintf("draft-%d", i), StreamID: "cam1", SessionID: "test", Type: "FIRE", Confidence: .95, PayloadJSON: "{}", WallTimeMS: now - 1000 + int64(i*100), CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	definition := `{"schema_version":1,"name":"未保存的火焰测试","enabled":false,"scope":{"stream_ids":["cam1"]},"when":{"event":"window.count_reached","entity":{"capability":"FIRE"},"window":{"window_ms":6000,"min_hits":2}},"then":{"event_type":"draft_fire","severity":"medium","channels":"inherit","deduplication":"rule_camera","cooldown_seconds":0}}`
	result := confidenceRequest(t, h, http.MethodPost, "/api/alert-rules/simulate", fmt.Sprintf(`{"from":%d,"to":%d,"definition":%s}`, now-2000, now, definition), 200)
	matches := result["matches"].([]any)
	if len(matches) != 1 || matches[0].(map[string]any)["event_id"] != "draft-1" {
		t.Fatalf("draft results should use new window semantics even while disabled: %v", result)
	}
	for _, table := range []string{"alert_rules", "rule_matches", "rule_runtime_state", "notification_outbox", "business_events"} {
		var count int
		if table == "alert_rules" {
			if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM alert_rules WHERE builtin_key IS NULL`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("draft was saved: count=%d err=%v", count, err)
			}
			continue
		}
		if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("draft wrote %s: count=%d err=%v", table, count, err)
		}
	}
}

func TestRuleMatchRetryEndpointRequeuesAnIsolatedMatch(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	ctx := context.Background()
	const id = "rm_test"
	now := time.Now().UnixMilli()
	if err := st.AdvanceRuleRuntime(ctx, id, "", now+1000, func(string, int64) (string, *store.RuleMatchRow, error) {
		return "{}", &store.RuleMatchRow{ID: id, RuleID: "test", StreamID: "cam1", DetectionEventID: "test", CandidateJSON: "{", CreatedAt: now}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordRuleMatchFailure(ctx, id, "invalid_candidate", now, 0, now); err != nil {
		t.Fatal(err)
	}
	response := confidenceRequest(t, h, http.MethodPost, "/api/alert-rule-matches/"+id+"/retry", "", 202)
	if response["queued"] != true {
		t.Fatalf("retry was not queued: %v", response)
	}
	if due, err := st.ListDeliverableRuleMatches(ctx, now); err != nil || len(due) != 1 || due[0].ID != id {
		t.Fatalf("match not requeued: %v %v", due, err)
	}
	confidenceRequest(t, h, http.MethodPost, "/api/alert-rule-matches/"+id+"/retry", "", 404)
}

func TestFrameRuleAPIValidationAndHistoricalSimulation(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	zone := testCalibrationZone(t, h)
	record := fmt.Sprintf(`{"schema_version":2,"name":"记录沙发停留","enabled":true,"scope":{"stream_ids":["cam1"]},"when":{"event":"zone.visit_recorded","entity":{"capability":"PET"},"zone_id":%q,"confirmation":{"lost_grace_ms":3000}},"then":{}}`, zone)
	created := confidenceRequest(t, h, http.MethodPost, "/api/alert-rules", `{"definition":`+record+`}`, 201)
	if !strings.Contains(created["summary"].(string), "仅记录") {
		t.Fatal(created)
	}
	confidenceRequest(t, h, http.MethodPut, "/api/alert-rules/"+created["id"].(string),
		`{"definition":`+customRuleJSON(zone)+`,"revision":1}`, 400)

	bad := strings.Replace(record, `"then":{}`, `"then":{"severity":"low"}`, 1)
	result := confidenceRequest(t, h, http.MethodPost, "/api/alert-rules/validate", `{"definition":`+bad+`}`, 200)
	if result["valid"] != false {
		t.Fatal(result)
	}
	person := `{"schema_version":2,"name":"人员出现","enabled":true,"scope":{"stream_ids":["cam1"]},"when":{"event":"presence.started","entity":{"capability":"PERSON"}},"then":{"event_type":"person_presence","cooldown_seconds":120}}`
	start := time.Now().Add(-time.Minute).UnixMilli()
	request := fmt.Sprintf(`{"definition":%s,"from":%d,"to":%d}`, person, start, start+1000)
	for i := int64(0); i < 3; i++ {
		frame := rules.FrameInput{Mode: "home", AnalysisFrame: rules.AnalysisFrame{
			StreamID: "cam1", SessionID: "test-session", FrameID: i + 1, WallTimeMS: start + i*500,
			Capabilities: map[string]string{"PERSON": "complete", "PET": "not_run"},
			Targets:      []rules.FrameTarget{{Capability: "PERSON", TrackID: "static", Confidence: .9, Attributes: map[string]bool{"moved": false}}},
		}}
		if i > 0 {
			frame.Targets = append(frame.Targets, rules.FrameTarget{Capability: "PERSON", TrackID: "entrant", Confidence: .9})
		}
		raw, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		_, err = st.SaveRuleAnalysisFrame(context.Background(), store.RuleAnalysisFrame{StreamID: frame.StreamID,
			SessionID: frame.SessionID, FrameID: frame.FrameID, TimeMS: frame.WallTimeMS, JSON: string(raw)})
		if err != nil {
			t.Fatal(err)
		}
	}
	complete := confidenceRequest(t, h, http.MethodPost, "/api/alert-rules/simulate", request, 200)
	if len(complete["matches"].([]any)) != 1 || complete["observation_count"] != float64(3) ||
		complete["history_incomplete"] != false {
		t.Fatal(complete)
	}
}
