package httpserver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/signer"
)

func TestAuthorizeLiveRequestRejectsInvalidOrExpiredCredentials(t *testing.T) {
	t.Parallel()
	sig := signer.New("fixture-media-secret", "fixture-live-secret")
	s := &Server{sig: sig}
	token, expiryMS := sig.IssueLiveToken("cam1", 1)
	for _, test := range []struct{ name, streamID, token string }{
		{"missing", "cam1", ""},
		{"malformed", "cam1", "invalid-token"},
		{"tampered", "cam1", token + "0"},
		{"wrong-stream", "cam2", token},
		{"missing-stream", "", token},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/live/frame?token="+url.QueryEscape(test.token), nil)
			_, cancel, ok := s.authorizeLiveRequest(response, request, test.streamID)
			defer cancel()
			if ok || response.Code != http.StatusForbidden {
				t.Fatalf("invalid live credential accepted: allowed=%v status=%d", ok, response.Code)
			}
		})
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/live/frame?token="+url.QueryEscape(token), nil)
	authorized, cancel, ok := s.authorizeLiveRequest(response, request, "cam1")
	if !ok {
		t.Fatal("newly issued live token was rejected")
	}
	deadline, bounded := authorized.Context().Deadline()
	if !bounded || deadline.UnixMilli() != expiryMS {
		cancel()
		t.Fatal("live request did not inherit the signed token expiry")
	}
	cancel()
	if !errors.Is(authorized.Context().Err(), context.Canceled) {
		t.Fatal("live request cancellation did not cancel the authorized context")
	}
	<-time.After(time.Until(time.UnixMilli(expiryMS).Add(time.Millisecond)))
	response = httptest.NewRecorder()
	_, cancel, ok = s.authorizeLiveRequest(response, request, "cam1")
	defer cancel()
	if ok || response.Code != http.StatusForbidden {
		t.Fatalf("expired live token accepted: allowed=%v status=%d", ok, response.Code)
	}
}

func TestLiveMJPEGStopsAtSignedTokenExpiry(t *testing.T) {
	t.Parallel()
	sig := signer.New("fixture-media-secret", "fixture-live-secret")
	root := t.TempDir()
	rtc := go2rtc.NewManager(filepath.Join(root, "missing-go2rtc"), ":1984", ":8554", ":8555", filepath.Join(root, "go2rtc.yaml"), true)
	if _, err := rtc.UpsertStream("cam1", "mock://cam1"); err != nil {
		t.Fatal(err)
	}
	s := &Server{sig: sig, rtc: rtc, cfg: config.Config{MockFallback: true}}
	handlerDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		s.handleLiveMJPEG(w, r)
	}))
	defer server.Close()
	token, expiryMS := sig.IssueLiveToken("cam1", 1)
	client := &http.Client{Timeout: 4 * time.Second}
	response, err := client.Get(server.URL + "/live/mjpeg?stream_id=cam1&token=" + url.QueryEscape(token))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("live MJPEG status=%d", response.StatusCode)
	}
	body, readErr := io.ReadAll(response.Body)
	if timeout, ok := readErr.(net.Error); ok && timeout.Timeout() {
		t.Fatalf("MJPEG remained open until the client timed out: %v", readErr)
	}
	if !bytes.Contains(body, []byte("Content-Type: image/jpeg")) {
		t.Fatal("MJPEG connection closed without returning a frame")
	}
	if time.Now().Before(time.UnixMilli(expiryMS).Add(-50 * time.Millisecond)) {
		t.Fatal("MJPEG closed before its token expired")
	}
	select {
	case <-handlerDone:
	case <-time.After(time.Second):
		t.Fatal("MJPEG handler did not stop after token expiry")
	}
}

func TestLiveProxyCancelsContinuousUpstreamAtTokenExpiry(t *testing.T) {
	t.Parallel()
	upstreamCanceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamCanceled)
		w.Header().Set("Content-Type", "video/mp4")
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				_, _ = io.WriteString(w, "fixture-mp4-chunk\n")
				w.(http.Flusher).Flush()
			}
		}
	}))
	defer upstream.Close()
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	sig := signer.New("fixture-media-secret", "fixture-live-secret")
	s := &Server{sig: sig}
	proxyDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(proxyDone)
		authorized, cancel, ok := s.authorizeLiveRequest(w, r, "cam1")
		if !ok {
			return
		}
		defer cancel()
		proxy.ServeHTTP(w, authorized)
	}))
	defer server.Close()
	token, expiryMS := sig.IssueLiveToken("cam1", 1)
	client := &http.Client{Timeout: 4 * time.Second}
	response, err := client.Get(server.URL + "/live/mp4?token=" + url.QueryEscape(token))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "video/mp4" {
		t.Fatalf("proxy did not open a media stream: status=%d", response.StatusCode)
	}
	body, readErr := io.ReadAll(response.Body)
	if timeout, ok := readErr.(net.Error); ok && timeout.Timeout() {
		t.Fatalf("proxy remained open until the client timed out: %v", readErr)
	}
	if !bytes.Contains(body, []byte("fixture-mp4-chunk")) {
		t.Fatal("proxy did not forward upstream media bytes")
	}
	if time.Now().Before(time.UnixMilli(expiryMS).Add(-50 * time.Millisecond)) {
		t.Fatal("proxy stream closed before its token expired")
	}
	for name, done := range map[string]<-chan struct{}{"proxy": proxyDone, "upstream": upstreamCanceled} {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("%s handler did not stop after token expiry", name)
		}
	}
}
