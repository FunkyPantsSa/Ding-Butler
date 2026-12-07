package config

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
)

func startupLog(t *testing.T) string {
	t.Helper()
	var output bytes.Buffer
	Load().LogStartup(log.New(&output, "", 0))
	return output.String()
}

func clearStartupEnvironment(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "MEDIA_") || key == "ANALYZER_SERVICE_TOKEN" || key == "BFF_SESSION_SECRET" {
			t.Setenv(key, "")
		}
	}
}

func TestStartupLogShowsEffectiveDefaultsAndSources(t *testing.T) {
	clearStartupEnvironment(t)
	t.Setenv("MEDIA_HTTP_ADDR", "127.0.0.1:18091")
	t.Setenv("MEDIA_RECORD_SEGMENT_SEC", "invalid-private-value")
	t.Setenv("UNRELATED_PRIVATE_ENV", "unrelated-private-value")
	output := startupLog(t)
	for _, expected := range []string{
		"[media] startup pid=", "runtime=", "cwd=",
		`MEDIA_HTTP_ADDR="127.0.0.1:18091" source=environment`,
		`MEDIA_GRPC_ADDR="127.0.0.1:9091" source=default`,
		`MEDIA_RECORD_SEGMENT_SEC="60" source=default`,
		`MEDIA_SIGN_SECRET="<empty>" source=default`,
		`MEDIA_MI_CREDS_KEY="<empty>" source=default`,
	} {
		if !strings.Contains(output, expected) {
			t.Errorf("startup log is missing %q", expected)
		}
	}
	for _, private := range []string{"invalid-private-value", "UNRELATED_PRIVATE_ENV", "unrelated-private-value"} {
		if strings.Contains(output, private) {
			t.Fatal("startup log exposed unrelated environment or ignored configuration")
		}
	}
}

func TestStartupLogMasksFallbackAndDerivedCredentials(t *testing.T) {
	clearStartupEnvironment(t)
	t.Setenv("MEDIA_SIGN_SECRET", "test-private-media-sign-secret-0123456789")
	t.Setenv("BFF_SESSION_SECRET", "test-private-bff-session-secret-0123456789")
	output := startupLog(t)
	for _, expected := range []string{
		`MEDIA_SIGN_SECRET="***" source=environment`,
		`MEDIA_MI_CREDS_KEY="***" source=derived via=MEDIA_SIGN_SECRET`,
		`MEDIA_SERVICE_TOKEN="***" source=derived via=MEDIA_SIGN_SECRET`,
		`MEDIA_ANALYZER_SERVICE_TOKEN="***" source=derived via=BFF_SESSION_SECRET`,
	} {
		if !strings.Contains(output, expected) {
			t.Errorf("startup log is missing %q", expected)
		}
	}
	cfg := Load()
	for _, private := range []string{cfg.SignSecret, os.Getenv("BFF_SESSION_SECRET"), cfg.MediaServiceTokenValue(), cfg.AnalyzerServiceToken} {
		if strings.Contains(output, private) {
			t.Fatal("startup log exposed a signing, encryption, or derived service credential")
		}
	}
	t.Setenv("ANALYZER_SERVICE_TOKEN", "test-private-explicit-service-token-0123456789")
	output = startupLog(t)
	if !strings.Contains(output, `MEDIA_ANALYZER_SERVICE_TOKEN="***" source=environment via=ANALYZER_SERVICE_TOKEN`) || strings.Contains(output, os.Getenv("ANALYZER_SERVICE_TOKEN")) {
		t.Fatal("shared analyzer token source or masking is incorrect")
	}
}

func TestStartupLogRedactsConnectionCredentialsAndTokenURLs(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		visible     []string
		private     []string
	}{
		{"MEDIA_DATABASE_URL", "postgres://test-private-user:test-p%40ss%27word@db.example:5432/butler?sslmode=require&password=test-private-query&user=test-private-query-user", []string{"db.example:5432/butler", "sslmode=require"}, []string{"test-private-user", "test-p%40ss%27word", "test-p@ss'word", "test-private-query"}},
		{"MEDIA_DATABASE_URL", "host=db.example port=5432 dbname=butler user='test-private user' password='private\\'pass' sslmode=require options='https://example.invalid/options'", []string{"db.example", "butler", "require"}, []string{"test-private user", "test-private'pass", "example.invalid/options"}},
		{"MEDIA_DATABASE_URL", "host=db.example password='unterminated test-private-password", nil, []string{"db.example", "test-private-password"}},
		{"MEDIA_ONVIF_BASE", "http://test-private-camera-user:test-private-camera-password@camera.example/private-path?access_token=test-private-query#private-fragment", []string{"camera.example"}, []string{"test-private-camera-user", "test-private-camera-password", "private-path", "test-private-query", "private-fragment"}},
		{"MEDIA_S3_ENDPOINT", "test-private-s3-user:test-private-s3-password@s3.example:9000", []string{"s3.example:9000"}, []string{"test-private-s3-user", "test-private-s3-password"}},
		{"MEDIA_S3_ENDPOINT", "test-private-s3-user:test-private-s3-password@s3.example:9000 trailing", nil, []string{"test-private-s3-user", "test-private-s3-password", "trailing"}},
		{"MEDIA_HTTP_ADDR", "127.0.0.1:8091?token=test-private-query-token", nil, []string{"test-private-query-token"}},
		{"MEDIA_HTTP_ADDR", "127.0.0.1:8091%3Ftoken=test-private-query-token", nil, []string{"test-private-query-token"}},
		{"MEDIA_HTTP_ADDR", "127.0.0.1:8091%253Ftoken=test-private-query-token", nil, []string{"test-private-query-token"}},
		{"MEDIA_S3_ENDPOINT", "test-private-user:test-private-password%40s3.example:9000", nil, []string{"test-private-user", "test-private-password"}},
		{"MEDIA_DATABASE_URL", "postgres://test-private-user:test-private'password@db.example/butler", []string{"db.example/butler"}, []string{"test-private-user", "test-private'password"}},
	} {
		t.Run(tc.name+"/"+tc.value[:min(20, len(tc.value))], func(t *testing.T) {
			clearStartupEnvironment(t)
			t.Setenv(tc.name, tc.value)
			output := startupLog(t)
			for _, visible := range tc.visible {
				if !strings.Contains(output, visible) {
					t.Errorf("diagnostic lost useful connection detail %q", visible)
				}
			}
			for _, private := range tc.private {
				if strings.Contains(output, private) {
					t.Errorf("startup log exposed private connection detail %q", private)
				}
			}
		})
	}
}
