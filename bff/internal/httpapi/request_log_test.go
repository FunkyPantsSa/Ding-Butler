package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func TestRequestDiagnosticsCorrelatesAndRedacts(t *testing.T) {
	var output bytes.Buffer
	r := chi.NewRouter()
	r.Use(requestDiagnostics(log.New(&output, "", 0)))
	r.Post("/api/streams/{id}/analysis", func(w http.ResponseWriter, r *http.Request) {
		if middleware.GetReqID(r.Context()) != w.Header().Get("X-Request-ID") {
			t.Error("response and downstream context have different request IDs")
		}
		w.WriteHeader(http.StatusBadGateway)
	})
	req := httptest.NewRequest("POST", "/api/streams/cam1/analysis?token=test-query-secret", strings.NewReader(`{"password":"test-body-secret"}`))
	req.Header.Set("X-Request-ID", "browser-secret")
	req.Header.Set("Cookie", "session=test-cookie-secret")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if id := w.Header().Get("X-Request-ID"); len(id) != 32 || id == "browser-secret" {
		t.Fatalf("expected a generated request ID, got %q", id)
	}
	line := output.String()
	for _, want := range []string{`route="/api/streams/{id}/analysis"`, `resource_id="cam1"`, `status=502`, `level=ERROR`, `elapsed_ms=`, w.Header().Get("X-Request-ID")} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in %s", want, line)
		}
	}
	for _, secret := range []string{"test-query-secret", "test-body-secret", "browser-secret", "test-cookie-secret"} {
		if strings.Contains(line, secret) {
			t.Errorf("logged %s", secret)
		}
	}
	output.Reset()
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/unknown/path-secret?token=test-query-secret", nil))
	if strings.Contains(output.String(), "path-secret") || !strings.Contains(output.String(), `route="<unmatched>"`) {
		t.Fatalf("unmatched URL leaked or was not logged: %s", &output)
	}
}

func TestRequestDiagnosticsPreservesFlushingAndQuietReads(t *testing.T) {
	var output bytes.Buffer
	r := chi.NewRouter()
	r.Use(requestDiagnostics(log.New(&output, "", 0)))
	r.Get("/api/events/stream", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("logging wrapper removed SSE flushing")
		}
		_, _ = io.WriteString(w, "data: ready\n\n")
		flusher.Flush()
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/events/stream", nil))
	if !w.Flushed || output.Len() != 0 {
		t.Fatalf("expected working SSE and no successful polling log: flushed=%t output=%s", w.Flushed, &output)
	}
	for _, tc := range []struct {
		method, route string
		status        int
		elapsed       time.Duration
		want          bool
	}{
		{"GET", "/healthz", 200, time.Millisecond, false},
		{"GET", "/healthz", 503, time.Millisecond, true},
		{"GET", "/api/streams", 200, 3 * time.Second, true},
		{"GET", "/api/events/stream", 200, time.Hour, false},
		{"POST", "/api/auth/login", 200, time.Millisecond, true},
		{"GET", "/api/streams", 401, time.Millisecond, true},
	} {
		if got := shouldLogRequest(tc.method, tc.route, tc.status, tc.elapsed); got != tc.want {
			t.Errorf("%+v: got %t", tc, got)
		}
	}
}

type diagnosticRoundTripper func(*http.Request) (*http.Response, error)

func (fn diagnosticRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestUpstreamDiagnosticsPropagateOnlyIDAndHideErrors(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	ctx := context.WithValue(context.Background(), middleware.RequestIDKey, "generated-id")
	req := httptest.NewRequest("POST", "http://test-user:test-url-secret@service.test/path-secret?token=test-query-secret", nil).WithContext(ctx)
	// Client requests must not have the server-only RequestURI populated.
	req.RequestURI = ""
	client := &http.Client{Transport: diagnosticRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("X-Request-ID") != "generated-id" {
			t.Error("upstream request has no correlation ID")
		}
		return nil, errors.New("failure involving test-url-secret and private-response")
	})}
	if _, err := doServiceRequest(client, req, "media"); err == nil {
		t.Fatal("transport error was swallowed")
	}
	if req.Header.Get("X-Request-ID") != "" {
		t.Fatal("caller request was mutated")
	}
	line := output.String()
	if !strings.Contains(line, `request_id="generated-id"`) || !strings.Contains(line, "reason=transport") {
		t.Fatalf("missing safe diagnostics: %s", line)
	}
	for _, secret := range []string{"test-url-secret", "path-secret", "test-query-secret", "private-response"} {
		if strings.Contains(line, secret) {
			t.Errorf("upstream log leaked %s", secret)
		}
	}
}
