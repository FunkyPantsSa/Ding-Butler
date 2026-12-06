package httpapi

import (
	"context"
	"net/http"
	"reflect"
	"strconv"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestCalibrationHistoryRestoreAndCleanup(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()
	ctx := context.Background()
	if _, err := st.DB().ExecContext(ctx, `UPDATE calibrations SET snapshot_ref = '/api/media/ref_original', preset_id = 3 WHERE stream_id = 'cam1' AND version = 1`); err != nil {
		t.Fatal(err)
	}
	original, err := st.GetCalibrationVersion(ctx, "cam1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertStream(ctx, store.Stream{ID: "cam2", Name: "Other camera", InternalRTSPURL: "mock://cam2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveCalibration(ctx, "cam2", 0, 640, 360, nil, ""); err != nil {
		t.Fatal(err)
	}

	const path = "/api/streams/cam1/calibrations"
	for range 2 {
		confidenceRequest(t, h, http.MethodPut, "/api/streams/cam1/calibration", `{"preset_id":4}`, http.StatusOK)
	}
	confidenceRequest(t, h, http.MethodDelete, path+"/3", "", http.StatusConflict)
	confidenceRequest(t, h, http.MethodPost, path+"/1/restore", `{"current_version":2}`, http.StatusConflict)
	confidenceRequest(t, h, http.MethodPost, path+"/3/restore", `{"current_version":3}`, http.StatusConflict)
	confidenceRequest(t, h, http.MethodPost, path+"/404/restore", `{"current_version":3}`, http.StatusNotFound)
	restored := confidenceRequest(t, h, http.MethodPost, path+"/1/restore", `{"current_version":3}`, http.StatusOK)
	if restored["version"] != float64(4) || restored["snapshot_url"] != "/api/media/ref_original" || restored["retry_pending"] != false {
		t.Fatalf("incorrect restore result: %v", restored)
	}
	latest, err := st.GetLatestCalibration(ctx, "cam1")
	if err != nil || latest.Version != 4 || latest.PresetID != original.PresetID || latest.ResolutionW != original.ResolutionW || latest.ResolutionH != original.ResolutionH || latest.SnapshotRef != original.SnapshotRef || !reflect.DeepEqual(latest.Polygons, original.Polygons) {
		t.Fatalf("restore did not preserve calibration data: %+v, %v", latest, err)
	}
	confidenceRequest(t, h, http.MethodPost, path+"/1/restore", `{"current_version":3}`, http.StatusConflict)
	confidenceRequest(t, h, http.MethodDelete, path+"/2", "", http.StatusOK)
	confidenceRequest(t, h, http.MethodDelete, path+"/2", "", http.StatusNotFound)
	pruned := confidenceRequest(t, h, http.MethodPost, path+"/cleanup", `{"before_version":3}`, http.StatusOK)
	if pruned["deleted_count"] != float64(1) {
		t.Fatalf("cleanup count with version gaps: %v", pruned)
	}
	items := confidenceRequest(t, h, http.MethodGet, path, "", http.StatusOK)["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["version"] != float64(4) || items[1].(map[string]any)["version"] != float64(3) {
		t.Fatalf("incorrect history after cleanup: %v", items)
	}
	confidenceRequest(t, h, http.MethodPost, path+"/cleanup", `{"before_version":100}`, http.StatusOK)
	confidenceRequest(t, h, http.MethodDelete, path+"/4", "", http.StatusConflict)
	response := confidenceRequest(t, h, http.MethodPut, "/api/streams/cam1/calibration", `{}`, http.StatusOK)
	if response["version"] != float64(5) {
		t.Fatalf("version was reused after cleanup: %v", response)
	}
	if _, err := st.GetCalibrationVersion(ctx, "cam2", 1); err != nil {
		t.Fatalf("cleanup changed a different camera: %v", err)
	}
}

func TestCalibrationHistoryRestoreRetainsPendingWorkAndRuleReferences(t *testing.T) {
	t.Run("pending", func(t *testing.T) {
		h, _, st, _, cleanup := setupTestRouter(t)
		defer cleanup()
		ctx := context.Background()
		current, err := st.SaveCalibration(ctx, "cam1", 1, 640, 360, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		result := confidenceRequest(t, h, http.MethodPost, "/api/streams/cam1/calibrations/1/restore", `{"current_version":`+strconv.Itoa(current.Version)+`}`, http.StatusBadGateway)
		if result["configuration_saved"] != true || result["retry_pending"] != true || result["version"] != float64(current.Version+1) {
			t.Fatalf("incorrect pending restoration: %v", result)
		}
		confidenceRequest(t, h, http.MethodPost, "/api/streams/cam1/calibrations/cleanup", `{"before_version":100}`, http.StatusOK)
		if pending, err := st.GetSetting(ctx, store.CalibrationPendingKey("cam1")); err != nil || pending != strconv.Itoa(current.Version+1) {
			t.Fatalf("cleanup removed pending analyzer work: %q, %v", pending, err)
		}
	})
	t.Run("enabled rule", func(t *testing.T) {
		h, _, st, _, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
		defer cleanup()
		zone := testCalibrationZone(t, h)
		confidenceRequest(t, h, http.MethodPost, "/api/alert-rules", `{"definition":`+customRuleJSON(zone)+`}`, http.StatusCreated)
		confidenceRequest(t, h, http.MethodPost, "/api/streams/cam1/calibrations/1/restore", `{"current_version":2}`, http.StatusConflict)
		latest, err := st.GetLatestCalibration(context.Background(), "cam1")
		if err != nil || latest.Version != 2 {
			t.Fatalf("blocked restore changed current calibration: %+v, %v", latest, err)
		}
	})
}
