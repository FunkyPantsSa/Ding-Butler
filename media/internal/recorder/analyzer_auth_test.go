package recorder

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestAnalyzerSnapshotsRequireAndSendServiceCredential(t *testing.T) {
	jpeg := makeTestJPEG(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/snapshot/cam1" || r.Header.Get("Authorization") != "Bearer configured-analyzer-service-token" || r.Header.Get("Cookie") != "" {
			t.Error("snapshot request missing service credential or forwarding browser state")
		}
		_, _ = w.Write(jpeg)
	}))
	defer server.Close()
	r := &Recorder{}
	r.SetAnalyzerHTTPBase(server.URL)
	if _, ok := r.FetchAnalyzerSnapshot(context.Background(), "cam1"); ok || requests.Load() != 0 {
		t.Fatal("unconfigured snapshot client sent an unauthenticated request")
	}
	r.SetAnalyzerServiceToken("configured-analyzer-service-token")
	if _, ok := r.FetchAnalyzerSnapshot(context.Background(), "cam1"); !ok || requests.Load() != 1 {
		t.Fatal("authenticated analyzer frame was not returned")
	}
}

func TestAnalyzerSnapshotDoesNotForwardTokenOnRedirect(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer server.Close()
	r := &Recorder{}
	r.SetAnalyzerHTTPBase(server.URL)
	r.SetAnalyzerServiceToken("configured-analyzer-service-token")
	if _, ok := r.FetchAnalyzerSnapshot(context.Background(), "cam1"); ok || redirected.Load() {
		t.Fatal("snapshot client followed a service credential redirect")
	}
}
