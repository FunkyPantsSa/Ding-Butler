package go2rtc

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// No consumer is opened: this checks the deployed API and configuration
// lifecycle without contacting a camera or Xiaomi's cloud.
func TestGo2RTC110FormalStreamsFromEmptyRuntimeConfig(t *testing.T) {
	binary, err := filepath.Abs("../../../bin/go2rtc")
	if err != nil {
		t.Fatal(err)
	}
	version, err := exec.Command(binary, "-version").Output()
	if err != nil || !strings.Contains(string(version), "version 1.10.0") {
		t.Skip("deployed go2rtc 1.10.0 binary is unavailable")
	}
	var reservations []net.Listener
	freeAddr := func() string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		reservations = append(reservations, listener)
		t.Cleanup(func() { _ = listener.Close() })
		return listener.Addr().String()
	}
	path := filepath.Join(t.TempDir(), "go2rtc.yaml")
	m := NewManager(binary, freeAddr(), freeAddr(), freeAddr(), path, false)
	m.onvifBin = ""
	if err := m.writeConfig(); err != nil {
		t.Fatal(err)
	}
	initial, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var initialConfig struct {
		Streams map[string][]string `yaml:"streams"`
	}
	if err := yaml.Unmarshal(initial, &initialConfig); err != nil {
		t.Fatal(err)
	}
	if len(initialConfig.Streams) != 0 {
		t.Fatal("test requires an initially empty stream map")
	}
	for _, listener := range reservations {
		_ = listener.Close()
	}
	client := &http.Client{Timeout: time.Second}
	start := func() func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); m.runOnce(ctx) }()
		var once sync.Once
		stop := func() {
			once.Do(func() {
				cancel()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("isolated go2rtc did not exit")
				}
			})
		}
		t.Cleanup(stop)
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			resp, err := client.Get(m.APIBaseURL() + "/api/schemes")
			if err == nil {
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK && strings.Contains(string(body), "xiaomi") {
					return stop
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("isolated go2rtc did not become ready")
		return stop
	}
	assertSource := func(streamID, want string) {
		t.Helper()
		want = preferTCPForXiaomi(want)
		resp, err := client.Get(m.APIBaseURL() + "/api/streams?src=" + url.QueryEscape(streamID))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var info struct {
			Producers []struct {
				URL string `json:"url"`
			} `json:"producers"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
			t.Fatal(err)
		}
		// The API masks userinfo even for dormant producers. Compare the
		// remaining URL so subtype/path changes still have to match exactly.
		withoutUserinfo := func(source string) string {
			u, err := url.Parse(source)
			if err != nil {
				t.Fatal(err)
			}
			u.User = nil
			return u.String()
		}
		if resp.StatusCode != http.StatusOK || len(info.Producers) != 1 || withoutUserinfo(info.Producers[0].URL) != withoutUserinfo(want) {
			t.Fatalf("runtime source was not applied: status=%d info=%+v", resp.StatusCode, info)
		}
	}
	stop := start()
	const low = "xiaomi://test-regression:cn@127.0.0.1?did=test&model=test&subtype=sd"
	const high = "xiaomi://test-regression:cn@127.0.0.1?did=test&model=test&subtype=hd"
	const rtspLow = "rtsp://test-regression:test-secret@127.0.0.1/live?channel=1&subtype=sd"
	const rtspHigh = "rtsp://test-regression:test-secret@127.0.0.1/live?channel=1&subtype=hd"
	const rtspCollision = "rtsp://192.0.2.1/live"
	if _, err := m.UpsertStream("live", low); err != nil {
		t.Fatalf("first formal registration after empty startup failed: %v", err)
	}
	assertSource("live", low)
	assertRejectedReplacement := func(previous string) {
		t.Helper()
		if _, err := m.UpsertStream("mi_regression", "unsupported://invalid-source"); err == nil {
			t.Fatal("unsupported source was accepted")
		}
		assertSource("mi_regression", previous)
	}
	// PATCH can alias an external RTSP URL to an unrelated local stream with
	// the same path. Formal updates must retain the actual external source.
	for _, source := range []string{rtspCollision, rtspCollision, low, low, high, rtspLow, rtspLow, rtspHigh, high} {
		if _, err := m.UpsertStream("mi_regression", source); err != nil {
			t.Fatalf("formal registration after empty startup failed: %v", err)
		}
		assertSource("mi_regression", source)
		assertSource("live", low)
		if source == rtspHigh {
			assertRejectedReplacement(source)
		}
	}
	assertRejectedReplacement(high)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Streams map[string][]string `yaml:"streams"`
	}
	if err := yaml.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	if sources := config.Streams["mi_regression"]; len(sources) != 1 || sources[0] != preferTCPForXiaomi(high) {
		t.Fatal("authoritative configuration did not retain the last successful source")
	}
	copies, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".go2rtc-runtime-*.yaml"))
	if err != nil || len(copies) != 1 {
		t.Fatal("missing private runtime configuration")
	}
	runtimeConfig, err := os.ReadFile(copies[0])
	if err != nil {
		t.Fatal(err)
	}
	runtimeInfo, err := os.Stat(copies[0])
	if err != nil {
		t.Fatal(err)
	}
	authoritativeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if copies[0] == path || os.SameFile(runtimeInfo, authoritativeInfo) {
		t.Fatal("subprocess runtime configuration aliases the authoritative file")
	}
	var runtimeDoc struct {
		Streams map[string][]string `yaml:"streams"`
	}
	if err := yaml.Unmarshal(runtimeConfig, &runtimeDoc); err != nil {
		t.Fatal(err)
	}
	if sources := runtimeDoc.Streams["mi_regression"]; len(sources) != 1 || sources[0] != preferTCPForXiaomi(high) {
		t.Fatal("subprocess runtime configuration did not retain the last successful source")
	}
	stop()
	stop = start()
	assertSource("mi_regression", high)
	assertSource("live", low)
	stop()
}
