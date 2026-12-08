package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/go-chi/chi/v5"
)

func TestMediaProxyUsesInternalAddressAndServiceCredential(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.URL.Path != "/relay/mi/creds" || r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "Bearer service-secret" {
			t.Errorf("incorrect media request: path=%s auth=%s", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"configured":true}`)
	}))
	defer srv.Close()
	h := &Handler{cfg: config.Config{MediaInternalBase: srv.URL + "/relay/?old=value#unused", MediaPublicBase: "auto", MediaSignSecret: "service-secret", MediaServiceToken: "service-secret"}}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/mi/creds?unexpected=value", nil)
	r.Header.Set("Cookie", "mb_session=browser-session")
	r.Header.Set("Authorization", "Bearer browser-token")
	h.proxyMediaJSON(w, r, http.MethodGet, "/mi/creds")
	if !called || w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"configured":true`) {
		t.Fatalf("proxy failed: called=%v code=%d body=%s", called, w.Code, w.Body.String())
	}
}

func TestMediaJSONProxyRejectsInternalRedirect(t *testing.T) {
	upstream := http.NewServeMux()
	upstream.HandleFunc("/mi/creds", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/another-route", http.StatusFound)
	})
	upstream.HandleFunc("/another-route", func(w http.ResponseWriter, r *http.Request) {
		t.Error("media JSON proxy followed a redirect")
		w.WriteHeader(http.StatusOK)
	})
	server := httptest.NewServer(upstream)
	defer server.Close()

	h := &Handler{cfg: config.Config{MediaInternalBase: server.URL}}
	w := httptest.NewRecorder()
	h.proxyMediaJSON(w, httptest.NewRequest(http.MethodGet, "/api/mi/creds", nil), http.MethodGet, "/mi/creds")
	if w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for media redirect, got %d", w.Code)
	}
}

func TestMediaAutoBaseHandlesIPv6(t *testing.T) {
	h := &Handler{cfg: config.Config{MediaPublicBase: "auto"}}
	r := httptest.NewRequest(http.MethodGet, "http://[::1]:8080/api/streams", nil)
	if got := h.mediaPublicBaseForRequest(r); got != "http://[::1]:8091" {
		t.Fatalf("invalid IPv6 base %q", got)
	}
}

func TestUpdateStreamDatabaseFailureReturnsError(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	st.Close()
	h := &Handler{st: st}
	r := httptest.NewRequest(http.MethodPut, "/api/streams/cam1", strings.NewReader(`{"name":"updated"}`))
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("id", "cam1")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, ctx))
	w := httptest.NewRecorder()
	h.handleUpdateStream(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("got status %d", w.Code)
	}
}

func TestStreamIDPathTraversalIsRejected(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/streams", strings.NewReader(`{"id":"../escape","name":"invalid"}`))
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unsafe stream ID accepted: %d %s", w.Code, w.Body.String())
	}
	if _, err := st.GetStream(context.Background(), "../escape"); err == nil {
		t.Fatal("unsafe stream persisted")
	}
}
