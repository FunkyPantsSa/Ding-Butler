package go2rtc

import (
	"net/http"
	"net/http/httptest"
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
	m.reloadStreamAPI("cam1", source)
	if !called {
		t.Fatal("go2rtc API was not called")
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
