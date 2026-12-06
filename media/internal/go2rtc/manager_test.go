package go2rtc

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReloadPreservesSourceQueryAndCredentials(t *testing.T) {
	const source = "rtsp://test-user:test-p@ss@192.0.2.1/live?channel=1&subtype=0#fragment"
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Method != http.MethodPut || r.URL.Query().Get("name") != "cam1" || r.URL.Query().Get("src") != source {
			t.Errorf("go2rtc received corrupted request: %s", r.URL)
		}
	}))
	defer srv.Close()
	m := NewManager("", strings.TrimPrefix(srv.URL, "http://"), ":8554", ":8555", "", true)
	if err := m.reloadStreamAPI("cam1", source); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("go2rtc API was not called")
	}
}

func TestPreferTCPForXiaomiUnlessTransportWasSet(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{
			name:   "CS2 defaults to TCP",
			source: "xiaomi://test-user:test-pass@camera?vendor=cs2&did=1",
			want:   "tcp",
		},
		{
			name:   "model routed to MISS defaults to TCP",
			source: "xiaomi://test-user:test-pass@camera?did=1&model=camera",
			want:   "tcp",
		},
		{
			name:   "029a02 keeps the device default transport",
			source: "xiaomi://test-user:test-pass@camera?did=1&model=chuangmi.camera.029a02&subtype=hd&channel=1&subdid=2&extra=keep%2Bme#fragment",
			want:   "",
		},
		{
			name:   "029a02 empty transport keeps device negotiation",
			source: "xiaomi://test-user:test-pass@camera?did=1&model=chuangmi.camera.029a02&transport=",
			want:   "",
		},
		{
			name:   "029a02 explicit TCP is preserved",
			source: "xiaomi://test-user:test-pass@camera?did=1&model=chuangmi.camera.029a02&transport=tcp",
			want:   "tcp",
		},
		{
			name:   "029a02 explicit UDP is preserved",
			source: "xiaomi://test-user:test-pass@camera?did=1&model=chuangmi.camera.029a02&transport=udp",
			want:   "udp",
		},
		{
			name:   "039a01 still defaults to TCP",
			source: "xiaomi://test-user:test-pass@camera?did=1&model=chuangmi.camera.039a01",
			want:   "tcp",
		},
		{
			name:   "explicit UDP is preserved",
			source: "xiaomi://test-user:test-pass@camera?vendor=cs2&transport=udp",
			want:   "udp",
		},
		{
			name:   "other source is untouched",
			source: "rtsp://camera/live",
			want:   "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := preferTCPForXiaomi(tt.source)
			if tt.want == "" {
				if got != tt.source {
					t.Fatalf("unexpected source rewrite")
				}
				return
			}
			u, err := url.Parse(got)
			if err != nil {
				t.Fatal(err)
			}
			if got := u.Query().Get("transport"); got != tt.want {
				t.Fatalf("transport=%q, want %q", got, tt.want)
			}
		})
	}
}

func TestUpsert029a02ReplacesPreviouslyForcedTCP(t *testing.T) {
	const source = "xiaomi://test-user:cn@192.0.2.1?did=1&model=chuangmi.camera.029a02&subtype=hd"
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		switch r.Method {
		case http.MethodDelete:
			if r.URL.Query().Get("src") != "cam1" {
				t.Error("removed the wrong stream")
			}
		case http.MethodPut:
			if r.URL.Query().Get("name") != "cam1" || r.URL.Query().Get("src") != source {
				t.Error("replacement did not preserve the device-default source")
			}
		default:
			t.Errorf("unexpected method: %s", r.Method)
		}
	}))
	defer server.Close()
	m := NewManager("", strings.TrimPrefix(server.URL, "http://"), ":8554", ":8555", filepath.Join(t.TempDir(), "go2rtc.yaml"), true)
	m.onvifBin = ""
	m.streams["cam1"] = StreamSpec{StreamID: "cam1", Source: source + "&transport=tcp"}
	m.running = true
	spec, err := m.UpsertStream("cam1", source)
	if err != nil {
		t.Fatal(err)
	}
	if !spec.SourceChanged || spec.Source != source || m.streams["cam1"].Source != source {
		t.Fatal("previously forced TCP source was not replaced with the device default")
	}
	if strings.Join(methods, ",") != "DELETE,PUT" {
		t.Fatalf("replacement methods=%v, want DELETE,PUT", methods)
	}
}

func TestEmptyRelayConfigurationAvoidsGo2RTC110YAMLPatchBug(t *testing.T) {
	for _, source := range []string{"", "mock://camera", "file:///tmp/camera.mp4"} {
		t.Run(source, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "go2rtc.yaml")
			m := NewManager("", ":1984", ":8554", ":8555", path, true)
			if source != "" {
				if _, err := m.UpsertStream("cam1", source); err != nil {
					t.Fatal(err)
				}
			} else if err := m.writeConfig(); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "streams: {}") {
				t.Fatal("empty relay map prevents go2rtc 1.10.0 from saving its first API stream")
			}
		})
	}
}

func TestRuntimeConfigurationKeepsCredentialsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file permission assertions")
	}
	for _, existing := range []bool{false, true} {
		name := "new"
		if existing {
			name = "existing-public"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "go2rtc.yaml")
			if existing {
				if err := os.WriteFile(path, []byte(strings.Repeat("old config", 100)), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			m := NewManager("", ":1984", ":8554", ":8555", path, true)
			if err := m.SetXiaomiAuth("test-user-id", "test-pass-token"); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("runtime credentials file permissions = %o, want 600", info.Mode().Perm())
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), "test-pass-token") || strings.Contains(string(raw), "old config") {
				t.Fatal("runtime configuration did not replace the old content with Xiaomi auth")
			}
			if err := m.SetXiaomiAuth("", ""); err != nil {
				t.Fatal(err)
			}
			raw, err = os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "test-pass-token") {
				t.Fatal("cleared credentials remain in runtime configuration")
			}
		})
	}
}
