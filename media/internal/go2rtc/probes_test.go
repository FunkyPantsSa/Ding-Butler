package go2rtc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func stringPointer(s string) *string { return &s }

func TestProbeSourceOnlyChangesSubtypeAndExplicitOptions(t *testing.T) {
	const source = "xiaomi://test-private-user:test-private-password@192.0.2.1?did=private-did&model=test&subtype=2&channel=old&subdid=old-device&custom=keep"
	for _, subtype := range ProbeSubtypes() {
		candidate, err := probeSource(source, subtype, ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got, _ := url.Parse(candidate)
		want, _ := url.Parse(source)
		q := want.Query()
		if subtype == "" {
			q.Del("subtype")
		} else {
			q.Set("subtype", subtype)
		}
		want.RawQuery = q.Encode()
		if got.String() != want.String() {
			t.Fatal("candidate changed a fixed source field")
		}
	}
	candidate, err := probeSource(source, "hd", ProbeOptions{Channel: stringPointer("2&token=not-a-query"), Subdid: stringPointer("")})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(candidate)
	if u.Query().Get("channel") != "2&token=not-a-query" || u.Query().Has("subdid") || u.Query().Has("token") || u.Query().Get("custom") != "keep" {
		t.Fatal("options were not encoded in isolation")
	}
	for _, opts := range []ProbeOptions{{Channel: stringPointer(strings.Repeat("x", 129))}, {Subdid: stringPointer("a\nb")}} {
		if _, err := probeSource(source, "hd", opts); !errors.Is(err, ErrInvalidProbeOptions) {
			t.Fatal("invalid options allowed")
		}
	}
	if _, err := probeSource(source, "unknown", ProbeOptions{}); err == nil {
		t.Fatal("unknown subtype allowed")
	}
	want := []string{"", "hd", "sd", "auto", "0", "1", "2", "3", "4", "5"}
	if !reflect.DeepEqual(ProbeSubtypes(), want) {
		t.Fatal("unexpected candidate list")
	}
	mutated := ProbeSubtypes()
	mutated[0] = "bad"
	if !reflect.DeepEqual(ProbeSubtypes(), want) {
		t.Fatal("caller mutated the fixed candidates")
	}
}

func TestTemporaryProbeLifecycleDoesNotTouchFormalStreamsOrConfig(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method)
		if r.Method == http.MethodPatch {
			if r.URL.Query().Get("name") != "qp_test_0" {
				t.Error("unexpected temporary name")
			}
			u, _ := url.Parse(r.URL.Query().Get("src"))
			if u.Query().Get("subtype") != "hd" || u.Query().Get("did") != "private-did" {
				t.Error("incorrect derived source")
			}
		} else if r.Method == http.MethodDelete && r.URL.Query().Get("src") != "qp_test_0" {
			t.Error("incorrect cleanup name")
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "go2rtc.yaml")
	const original = "streams:\n  official: [unchanged]\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	m := NewManager("", strings.TrimPrefix(server.URL, "http://"), ":8554", ":8555", path, true)
	m.streams["official"] = StreamSpec{StreamID: "official", Source: "xiaomi://test-user:cn@192.0.2.1?did=private-did&subtype=sd"}
	m.running = true
	if err := m.RegisterProbeSource(context.Background(), "official", "qp_test_0", "hd", ProbeOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(m.Streams()) != 1 || m.streams["official"].Source != "xiaomi://test-user:cn@192.0.2.1?did=private-did&subtype=sd" {
		t.Fatal("probe mutated formal source map")
	}
	if err := m.RemoveProbeSource(context.Background(), "qp_test_0"); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveProbeSource(context.Background(), "qp_test_0"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "PATCH,DELETE" {
		t.Fatalf("unexpected lifecycle: %v", calls)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != original {
		t.Fatal("formal config changed")
	}
	if m.ProbeRTSPURL("qp_test_0") != "rtsp://127.0.0.1:8554/qp_test_0" || m.ProbeRTSPURL("../official") != "" {
		t.Fatal("invalid RTSP relay URL")
	}
	// Even a legitimate-looking ID cannot overwrite/delete a formal source.
	m.streams["qp_formal"] = StreamSpec{StreamID: "qp_formal", Source: m.streams["official"].Source}
	if m.RegisterProbeSource(context.Background(), "official", "qp_formal", "hd", ProbeOptions{}) == nil {
		t.Fatal("formal source overwritten")
	}
	if m.RemoveProbeSource(context.Background(), "qp_formal") == nil {
		t.Fatal("formal source deleted")
	}
}

func TestFailedRegistrationStillAllowsCleanupAndErrorsAreSafe(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method)
		if r.Method == http.MethodPatch {
			http.Error(w, "xiaomi://test-private-user:test-private-password@host?token=test-private-token", 500)
		}
	}))
	defer server.Close()
	m := NewManager("", strings.TrimPrefix(server.URL, "http://"), ":8554", ":8555", "", true)
	m.running = true
	m.streams["official"] = StreamSpec{Source: "xiaomi://test-user:cn@host?did=private-did"}
	err := m.RegisterProbeSource(context.Background(), "official", "qp_failed", "hd", ProbeOptions{})
	if err == nil || strings.Contains(err.Error(), "private-") {
		t.Fatal("unsafe error")
	}
	if err = m.RemoveProbeSource(context.Background(), "qp_failed"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "PATCH,DELETE" {
		t.Fatal("failed registration leaked cleanup ownership")
	}
}

func TestProbeCandidatesUseOneFrozenRegisteredSource(t *testing.T) {
	var sources []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			sources = append(sources, r.URL.Query().Get("src"))
		}
	}))
	defer server.Close()
	m := NewManager("", strings.TrimPrefix(server.URL, "http://"), ":8554", ":8555", "", true)
	m.running = true
	m.streams["official"] = StreamSpec{StreamID: "official", Source: "xiaomi://test-user:cn@127.0.0.1?did=original&model=first&custom=fixed&channel=2&subtype=sd"}
	if err := m.FreezeProbeSource("official", "qp_frozen"); err != nil {
		t.Fatal(err)
	}
	defer m.ReleaseProbeSource("qp_frozen")
	if err := m.RegisterProbeSource(context.Background(), "official", "qp_frozen_0", "hd", ProbeOptions{}); err != nil {
		t.Fatal(err)
	}
	m.streams["official"] = StreamSpec{StreamID: "official", Source: "xiaomi://test-user:cn@127.0.0.1?did=changed&model=second&custom=new&channel=3&subtype=2"}
	if err := m.RegisterProbeSource(context.Background(), "official", "qp_frozen_1", "sd", ProbeOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(sources) != 2 {
		t.Fatal("missing candidate registration")
	}
	for _, source := range sources {
		u, _ := url.Parse(source)
		if u.Query().Get("did") != "original" || u.Query().Get("model") != "first" || u.Query().Get("custom") != "fixed" || u.Query().Get("channel") != "2" {
			t.Fatal("candidate mixed source from a concurrent camera edit")
		}
	}
	if err := m.RegisterProbeSource(context.Background(), "other", "qp_frozen_2", "hd", ProbeOptions{}); err == nil {
		t.Fatal("frozen source reused by another stream")
	}
	m.ReleaseProbeSource("qp_frozen")
	if len(m.probeSpecs) != 0 {
		t.Fatal("frozen source was not released")
	}
}

func TestProbeSnapshotRejectsUnstableOrUnsafeProducerData(t *testing.T) {
	body := `{"producers":[{"id":123,"bytes_recv":2048,"url":"xiaomi://test-private-user:test-private-pass@host?token=test-private-token","receivers":[{"codec":{"codec_name":"AAC","clock_rate":16000,"channels":1}},{"codec":{"codec_name":"test-private-token","clock_rate":16000,"channels":1}},{"codec":{"codec_name":"H265","clock_rate":90000}}]}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer server.Close()
	m := NewManager("", strings.TrimPrefix(server.URL, "http://"), ":8554", ":8555", "", true)
	m.running = true
	m.processGeneration = 7
	m.probeSources["qp_test"] = struct{}{}
	s, err := m.ProbeSnapshot(context.Background(), "qp_test")
	if err != nil || s.ProducerID != "7:123" || s.BytesReceived != 2048 || !reflect.DeepEqual(s.AudioTracks, []string{"AAC"}) {
		t.Fatalf("unexpected snapshot: %+v %v", s, err)
	}
	raw, _ := json.Marshal(s)
	if strings.Contains(string(raw), "private-") {
		t.Fatal("snapshot exposed raw data")
	}
	for _, invalid := range []string{`{"producers":[]}`, `{"producers":[{"id":123}]}`, `{"producers":[{"id":"test-private-token","bytes_recv":2048}]}`, `{"producers":[{"id":123,"bytes_recv":-1}]}`, `{"producers":[{"id":123,"bytes_recv":2048},{"id":124,"bytes_recv":4096}]}`} {
		body = invalid
		if _, err = m.ProbeSnapshot(context.Background(), "qp_test"); err == nil {
			t.Fatal("unstable producer accepted")
		}
	}
}

func TestReceiveBitrateRejectsResetIdentityAndInvalidWindow(t *testing.T) {
	a := ProbeSnapshot{ProducerID: "1:2", BytesReceived: 1000}
	b := ProbeSnapshot{ProducerID: "1:2", BytesReceived: 4000}
	if got := ReceiveBitrate(a, b, 2*time.Second); got == nil || *got != 12000 {
		t.Fatal("wrong receive bitrate")
	}
	for _, end := range []ProbeSnapshot{{ProducerID: "1:2", BytesReceived: 999}, {ProducerID: "2:2", BytesReceived: 4000}, {ProducerID: "", BytesReceived: 4000}} {
		if ReceiveBitrate(a, end, time.Second) != nil {
			t.Fatal("invalid counter sample accepted")
		}
	}
	if ReceiveBitrate(a, b, 0) != nil || ReceiveBitrate(a, b, -time.Second) != nil {
		t.Fatal("invalid sample window accepted")
	}
}

func TestRuntimeConfigCopyIsPrivateAndIndependent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "go2rtc.yaml")
	const config = "streams:\n  official: [private-source]\n"
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	m := NewManager("", ":1984", ":8554", ":8555", path, true)
	copyPath, err := m.createRuntimeConfig()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(copyPath)
	if copyPath == path {
		t.Fatal("runtime copy reused authoritative config")
	}
	info, err := os.Stat(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("runtime copy exposes credentials")
	}
	raw, _ := os.ReadFile(copyPath)
	if string(raw) != config {
		t.Fatal("runtime copy lost startup configuration")
	}
	if err := os.WriteFile(copyPath, []byte("rewritten by go2rtc"), 0600); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(path)
	if string(raw) != config {
		t.Fatal("runtime API changed authoritative config")
	}
}

// This optional integration check exercises the deployed 1.10.0 binary with
// isolated loopback ports and never opens a camera consumer. It catches PUT or
// DELETE persistence regressions that a fake HTTP server cannot reveal.
func TestGo2RTC110TemporaryAliasesNeverTouchAuthoritativeConfig(t *testing.T) {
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
		addr := listener.Addr().String()
		reservations = append(reservations, listener)
		return addr
	}
	path := filepath.Join(t.TempDir(), "go2rtc.yaml")
	m := NewManager(binary, freeAddr(), freeAddr(), freeAddr(), path, false)
	m.streams["official"] = StreamSpec{StreamID: "official", Source: "xiaomi://test-probe-user:cn@127.0.0.1?did=private-did&model=test&subtype=sd"}
	if err := m.writeConfig(); err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(path)
	originalInfo, _ := os.Stat(path)
	for _, listener := range reservations {
		_ = listener.Close()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.runOnce(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("go2rtc did not exit")
		}
	}()
	client := &http.Client{Timeout: 200 * time.Millisecond}
	ready := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		resp, err := client.Get(m.APIBaseURL() + "/api/schemes")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(body), "xiaomi") {
				ready = true
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Fatal("isolated go2rtc did not become ready")
	}
	if err := m.RegisterProbeSource(ctx, "official", "qp_integration_0", "hd", ProbeOptions{}); err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get(m.APIBaseURL() + "/api/streams?src=qp_integration_0")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatal("temporary alias was not registered")
	}
	if err := m.RemoveProbeSource(ctx, "qp_integration_0"); err != nil {
		t.Fatal(err)
	}
	resp, err = client.Get(m.APIBaseURL() + "/api/streams?src=qp_integration_0")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatal("temporary alias was not removed")
	}
	got, _ := os.ReadFile(path)
	info, _ := os.Stat(path)
	if string(got) != string(original) || !info.ModTime().Equal(originalInfo.ModTime()) {
		t.Fatal("probe lifecycle touched authoritative config")
	}
	if len(m.Streams()) != 1 {
		t.Fatal("temporary alias entered formal source map")
	}
	copies, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".go2rtc-runtime-*.yaml"))
	if err != nil || len(copies) != 1 {
		t.Fatal("missing private runtime copy")
	}
	for _, copyPath := range copies {
		raw, _ := os.ReadFile(copyPath)
		if strings.Contains(string(raw), "qp_integration") {
			t.Fatal("temporary source was persisted")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("isolated go2rtc did not exit")
	}
	copies, _ = filepath.Glob(filepath.Join(filepath.Dir(path), ".go2rtc-runtime-*.yaml"))
	if len(copies) != 0 {
		t.Fatal("private runtime config was not removed at shutdown")
	}
}
