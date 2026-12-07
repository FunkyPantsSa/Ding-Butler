package patrol

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestPatrolReopensSamplingWindowAfterRelayReconnect(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const source = "xiaomi://fixture@192.0.2.20?did=frames"
	if err := st.UpsertStream(ctx, store.Stream{ID: "cam", Name: "Camera", Enabled: true, Mode: "home", InternalRTSPURL: source}); err != nil {
		t.Fatal(err)
	}
	device, binding := store.PatrolBinding(source)
	_, err = st.SavePatrolPlan(ctx, store.PatrolPlan{StreamID: "cam", DeviceKey: device, SourceHash: binding,
		ProviderBinding: "test", Interval: 60, Settle: 1, Home: store.PatrolPosition{Provider: "onvif", Token: "test-home"},
		Points: []store.PatrolPosition{{Provider: "onvif", Token: "test-door"}}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := st.QueuePatrol(ctx, "cam", "reconnect", now); err != nil {
		t.Fatal(err)
	}
	run, err := st.ClaimPatrol(ctx, "worker", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PatrolStep(ctx, run, "capturing", 0, nil); err != nil {
		t.Fatal(err)
	}
	var captures, comparisons atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-service" {
			http.Error(w, "unexpected auth", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/streams/patrol-frames":
			attempt := captures.Add(1)
			frames := []store.PatrolFrame{
				{Source: "relay_ffmpeg", TimeSource: "decoder_receive", Session: "second", Sequence: 3, CapturedAt: now + 400, JPEG: []byte("first")},
				{Source: "relay_ffmpeg", TimeSource: "decoder_receive", Session: "second", Sequence: 4, CapturedAt: now + 800, JPEG: []byte("second")},
				{Source: "relay_ffmpeg", TimeSource: "decoder_receive", Session: "second", Sequence: 5, CapturedAt: now + 1200, JPEG: []byte("third")},
			}
			if attempt == 1 {
				frames[0].Session = "old"
				frames[0].CapturedAt = now - 200
				frames[1].Sequence = frames[0].Sequence
			}
			_ = json.NewEncoder(w).Encode(frames)
		case "/patrol/compare":
			comparisons.Add(1)
			_ = json.NewEncoder(w).Encode(store.PatrolComparison{Status: "verified"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	s := Service{Store: st, IO: Transport{
		MediaBase: upstream.URL, MediaToken: "test-service", AnalyzerBase: upstream.URL, AnalyzerToken: "test-service",
	}}
	frames, reason := s.stableFrames(ctx, run, 0, now)
	if reason != "" || len(frames) != 3 || frames[0].Session != "second" || captures.Load() != 2 || comparisons.Load() != 1 {
		t.Fatalf("unstable window was reused: reason=%q frames=%v captures=%d compares=%d", reason, frames, captures.Load(), comparisons.Load())
	}
}
