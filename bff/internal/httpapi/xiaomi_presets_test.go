package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/stream"
	"github.com/go-chi/chi/v5"
)

func TestXiaomiPresetProxyBindsDeviceAndInvalidatesCalibrationOnlyForMovement(t *testing.T) {
	_, _, st, redis, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()
	camera, err := st.GetStream(ctx, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	camera.InternalRTSPURL = "xiaomi://test-private-user:cn@192.0.2.2?did=private-did&model=vendor.camera.example"
	camera.Enabled = true
	if err := st.UpsertStream(ctx, *camera); err != nil {
		t.Fatal(err)
	}
	sourceHash := sha256.Sum256([]byte(camera.InternalRTSPURL))
	const position = "0"
	revision := strings.Repeat("b", 64)
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/streams/xiaomi-presets" ||
			r.Header.Get("Authorization") != "Bearer test-internal-token" || r.Header.Get("Cookie") != "" || r.URL.RawQuery != "" {
			t.Error("proxy included untrusted request attributes")
		}
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["stream_id"] != "cam1" || body["source_hash"] != hex.EncodeToString(sourceHash[:]) {
			t.Error("proxy did not bind the stored configuration")
		}
		switch body["command"] {
		case "list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"reason": "ready", "provider": "xiaomi_miot", "revision": revision, "can_goto": true,
				"presets": []map[string]string{{"token": position, "name": "门口"}},
				"message": "private-cloud-response", "credentials": "private-user",
			})
		case "goto":
			if body["token"] != position || body["revision"] != revision {
				t.Error("the exact ID or revision was lost")
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"reason": "accepted", "provider": "xiaomi_miot"})
		default:
			t.Error("unexpected operation")
		}
	}))
	defer media.Close()
	h := &Handler{st: st, streamMgr: stream.NewManager(st, redis, nil, nil), cfg: config.Config{
		MediaInternalBase: media.URL + "/internal?ignored=yes#fragment", MediaServiceToken: "test-internal-token",
	}}
	router := chi.NewRouter()
	router.Get("/streams/{id}/xiaomi-presets", h.handleXiaomiPresets)
	router.Post("/streams/{id}/xiaomi-presets", h.handleXiaomiPresets)
	request := func(method, payload string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/streams/cam1/xiaomi-presets?provider=untrusted", strings.NewReader(payload))
		r.Header.Set("Cookie", "session=private-session")
		router.ServeHTTP(w, r)
		return w
	}
	const staleKey = "stream:calibration:stale:cam1"
	w := request(http.MethodGet, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "门口") || strings.Contains(w.Body.String(), "private-") || redis.Exists(ctx, staleKey).Val() != 0 {
		t.Fatalf("invalid list query %d %s", w.Code, w.Body)
	}
	w = request(http.MethodPost, `{"command":"goto","token":"`+position+`","revision":"`+revision+`","url":"http://invalid"}`)
	if w.Code != http.StatusBadRequest || redis.Exists(ctx, staleKey).Val() != 0 {
		t.Fatalf("invalid command was not rejected: %d %s", w.Code, w.Body)
	}
	w = request(http.MethodPost, `{"command":"goto","token":"`+position+`","revision":"`+revision+`"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"calibration_stale":true`) || redis.Get(ctx, staleKey).Val() != "1" {
		t.Fatalf("confirmed goto did not invalidate calibration: %d %s", w.Code, w.Body)
	}
}
