package httpserver

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/miaccount"
	"github.com/ding-butler/mi-butler/media/internal/signer"
)

func TestMiCredentialStatusDistinguishesMissingAndUnreadableCredentials(t *testing.T) {
	for _, test := range []struct {
		name   string
		data   string
		status int
	}{
		{name: "missing", status: http.StatusOK},
		{name: "corrupt", data: "invalid credential json", status: http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "creds.json")
			if test.data != "" {
				if err := os.WriteFile(path, []byte(test.data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s := &Server{mi: miaccount.NewManager(path)}
			response := httptest.NewRecorder()
			s.handleMiCreds(response, httptest.NewRequest(http.MethodGet, "/mi/creds", nil))
			if response.Code != test.status {
				t.Fatalf("credential status = %d, want %d", response.Code, test.status)
			}
			if test.status == http.StatusOK && !bytes.Contains(response.Body.Bytes(), []byte(`"configured":false`)) {
				t.Fatal("missing credentials did not report unconfigured")
			}
		})
	}
}

func TestMiCredentialDeleteFailurePreservesGo2RTCAuth(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "creds.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "block-removal"), []byte("test-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "go2rtc.yaml")
	rtc := go2rtc.NewManager("", ":1984", ":8554", ":8555", configPath, true)
	if err := rtc.SetXiaomiAuth("123", "test-pass-token"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{mi: miaccount.NewManager(path), rtc: rtc}
	response := httptest.NewRecorder()
	s.handleMiCreds(response, httptest.NewRequest(http.MethodDelete, "/mi/creds", nil))
	if response.Code != http.StatusInternalServerError || bytes.Contains(response.Body.Bytes(), []byte(`"ok":true`)) {
		t.Fatalf("failed credential deletion reported success: status=%d", response.Code)
	}
	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("failed credential deletion cleared go2rtc authentication")
	}
}

func TestManagementRequiresBFFSecret(t *testing.T) {
	const secret = "test-management-secret"
	s := &Server{cfg: config.Config{ServiceToken: secret}}
	called := false
	handler := s.requireManagementAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, path := range []string{"/mi/creds", "/mi/devices", "/mi/login/start", "/mi/login/send-code", "/mi/login/verify", "/discover"} {
		for _, token := range []string{"", "Bearer wrong-secret", "Bearer " + secret} {
			called = false
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set("Authorization", token)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			want := http.StatusUnauthorized
			if token == "Bearer "+secret {
				want = http.StatusNoContent
			}
			if rec.Code != want || called != (want == http.StatusNoContent) {
				t.Fatalf("%s token %q: status=%d called=%v", path, token, rec.Code, called)
			}
		}
	}
	// Exercise the actual mux too, without calling any Xiaomi cloud endpoint.
	mi := miaccount.NewManager(filepath.Join(t.TempDir(), "creds.json"))
	actual := New(s.cfg, nil, mi, nil, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/mi/creds", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	w := httptest.NewRecorder()
	actual.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("authenticated /mi/creds = %d", w.Code)
	}
}

func TestSignedFilesCannotReadDataSecretsOrEscapeSymlinks(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "segments"), 0o755); err != nil {
		t.Fatal(err)
	}
	sig := signer.New("media-secret", "live-secret")
	s := &Server{cfg: config.Config{RecordDir: filepath.Join(root, "segments")}, sig: sig}
	outside := filepath.Join(t.TempDir(), "private.jpg")
	if err := os.WriteFile(outside, []byte("private file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "mi_creds.json"), []byte("private credentials"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "segments", "escape.jpg")); err != nil {
		t.Skip(err)
	}
	if err := os.WriteFile(filepath.Join(root, "segments", "valid.jpg"), []byte("valid media"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"mi_creds.json", http.StatusBadRequest},
		{"segments/escape.jpg", http.StatusNotFound},
		{"segments/valid.jpg", http.StatusOK},
	} {
		u, _ := sig.SignPath(tc.path, 60)
		w := httptest.NewRecorder()
		s.handleSignedFile(w, httptest.NewRequest(http.MethodGet, u, nil))
		if w.Code != tc.status {
			t.Fatalf("%s: status=%d want=%d", tc.path, w.Code, tc.status)
		}
	}
}

func TestManagementUsesScopedCredentialAndRejectsSigningKey(t *testing.T) {
	cfg := config.Config{SignSecret: "test-scoped-media-signing-secret"}
	called := false
	s := &Server{cfg: cfg}
	h := s.requireManagementAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = true; w.WriteHeader(http.StatusNoContent) }))
	for _, token := range []string{cfg.SignSecret, cfg.MediaServiceTokenValue()} {
		called = false
		req := httptest.NewRequest(http.MethodGet, "/storage", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		allowed := token == cfg.MediaServiceTokenValue()
		if called != allowed || allowed && w.Code != http.StatusNoContent || !allowed && w.Code != http.StatusUnauthorized {
			t.Fatal("management API accepted its signing key or rejected its scoped credential")
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/storage", nil)
	req.Header.Add("Authorization", "Bearer "+cfg.MediaServiceTokenValue())
	req.Header.Add("Authorization", "Bearer "+cfg.MediaServiceTokenValue())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatal("duplicate service credentials accepted")
	}
}
