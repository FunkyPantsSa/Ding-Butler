package httpserver

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestLoggingKeepsCredentialsOutAndPreservesRequestID(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	mux := http.NewServeMux()
	mux.HandleFunc("/files/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	})
	h := withRequestLogging(mux)
	req := httptest.NewRequest(http.MethodGet, "/files/secret-file.mp4?sig=secret-signature&token=secret-token", nil)
	req.Header.Set("Authorization", "Bearer secret-authorization")
	req.Header.Set("X-Request-ID", "request-123")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Header().Get("X-Request-ID") != "request-123" {
		t.Fatal("request ID was not returned")
	}
	for _, want := range []string{`request_id="request-123"`, `route="/files/"`, "status=404", "elapsed_ms="} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing %s: %s", want, output.String())
		}
	}
	if strings.Contains(output.String(), "secret-") {
		t.Fatalf("credentials or media path leaked: %s", output.String())
	}
}

func TestRequestLoggingQuietSuccessStillLogsFailuresAndUnknownPathsSafely(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	mux := http.NewServeMux()
	mux.HandleFunc("/live/frame", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("fail") != "" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	h := withRequestLogging(mux)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/live/frame?stream_id=cam1", nil))
	if output.Len() != 0 {
		t.Fatalf("successful live polling should be quiet: %s", output.String())
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/live/frame?stream_id=cam1&fail=1", nil))
	if !strings.Contains(output.String(), `stream_id="cam1" status=503`) {
		t.Fatalf("live failure was not logged: %s", output.String())
	}
	output.Reset()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/private-secret/token?token=secret-value", nil))
	if !strings.Contains(output.String(), `route="unmatched"`) || strings.Contains(output.String(), "secret") {
		t.Fatalf("unmatched path must not be logged verbatim: %s", output.String())
	}
}

func TestLoggedResponsePreservesFlushAndResponseController(t *testing.T) {
	original := httptest.NewRecorder()
	w := &loggedResponse{ResponseWriter: original}
	if err := http.NewResponseController(w).Flush(); err != nil {
		t.Fatal(err)
	}
	if !original.Flushed || w.status != http.StatusOK {
		t.Fatal("stream flush or implicit status lost")
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	if w.status != http.StatusOK || original.Code != http.StatusOK {
		t.Fatal("duplicate WriteHeader changed the logged response")
	}
	if _, _, err := http.NewResponseController(w).Hijack(); !errors.Is(err, http.ErrNotSupported) {
		t.Fatalf("unsupported hijack must keep its error, got %v", err)
	}
}
