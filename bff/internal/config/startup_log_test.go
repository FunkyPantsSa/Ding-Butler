package config

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

func TestStartupLogShowsEffectiveSourcesAndMasksCredentials(t *testing.T) {
	for key, value := range map[string]string{
		"BFF_HTTP_ADDR": "", "BFF_REDIS_DB": "not-an-integer-private",
		"BFF_SESSION_SECRET":      strings.Repeat("test-private-session", 3),
		"BFF_MEDIA_SIGN_SECRET":   strings.Repeat("test-private-media", 3),
		"BFF_MEDIA_SERVICE_TOKEN": "", "MEDIA_SERVICE_TOKEN": "",
		"BFF_ANALYZER_SERVICE_TOKEN": "", "ANALYZER_SERVICE_TOKEN": "",
		"BFF_ANALYZER_MODEL_TOKEN": "", "BFF_ADMIN_USER": "test-private-administrator",
		"BFF_REDIS_PASSWORD": "", "UNRELATED_SECRET": "test-private-unrelated-secret",
	} {
		t.Setenv(key, value)
	}
	cfg := Load()
	var output bytes.Buffer
	cfg.LogStartup(log.New(&output, "", 0))
	got := output.String()
	for _, want := range []string{
		"[bff] startup pid=", " runtime=", " cwd=",
		`BFF_HTTP_ADDR="127.0.0.1:8080" source=default`,
		`BFF_REDIS_DB="0" source=default`,
		`BFF_REDIS_PASSWORD="<empty>" source=default`,
		`BFF_ADMIN_USER="***" source=environment`,
		`BFF_MEDIA_SERVICE_TOKEN="***" source=derived via=BFF_MEDIA_SIGN_SECRET`,
		`BFF_ANALYZER_SERVICE_TOKEN="***" source=derived via=BFF_SESSION_SECRET`,
		`BFF_ANALYZER_MODEL_TOKEN="***" source=derived via=BFF_SESSION_SECRET`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing startup diagnostic %q", want)
		}
	}
	if strings.Count(got, "[bff] config ") != 23 {
		t.Fatal("startup log does not cover every effective config field")
	}
	for _, secret := range []string{"private-", cfg.MediaServiceTokenValue(), cfg.AnalyzerServiceTokenValue(), deriveServiceToken(cfg.SessionSecret, "ding-butler/analyzer-models/v1")} {
		if strings.Contains(got, secret) {
			t.Fatal("startup log disclosed a credential or unrelated environment variable")
		}
	}
	// The alias is the actual environment source when the BFF-specific value
	// is empty; the effective token must not be mistaken for a derived default.
	t.Setenv("MEDIA_SERVICE_TOKEN", strings.Repeat("test-private-alias", 3))
	output.Reset()
	Load().LogStartup(log.New(&output, "", 0))
	if !strings.Contains(output.String(), `BFF_MEDIA_SERVICE_TOKEN="***" source=environment via=MEDIA_SERVICE_TOKEN`) || strings.Contains(output.String(), "private-") {
		t.Fatal("fallback credential source was incorrect or exposed its value")
	}
}

func TestConnectionLogMasksURLAndKeywordCredentials(t *testing.T) {
	for _, tc := range []struct {
		value   string
		want    []string
		private []string
	}{
		{
			"postgres://test-private-user:test-private%40password@db.example:5432/butler?sslmode=require&password=test-private-query&token=test-private%252Ftoken#private-fragment",
			[]string{"db.example:5432", "/butler", "sslmode=require", "***"},
			[]string{"test-private-user", "test-private%40password", "test-private@password", "test-private-query", "test-private%252Ftoken", "private-fragment"},
		},
		{
			`host=db.example port=5432 dbname=butler user='test-private user' password='test-private\'quoted password' sslmode=disable options='-c private-option'`,
			[]string{`host="db.example"`, `port="5432"`, `dbname="butler"`, `sslmode="disable"`, `password="***"`, `user="***"`, `options="***"`},
			[]string{"private", "quoted password"},
		},
		{
			"postgres://test-private-user:test-private-password@%zz/butler",
			[]string{"<redacted invalid URL>"}, []string{"private"},
		},
		{
			`host=db.example password='test-private-unclosed`,
			[]string{"<redacted connection string>"}, []string{"private"},
		},
		{
			`host=db.example port=5432 dbname=butler user=test-private-user password=test-private-password options='https://private-option' sslmode=require`,
			[]string{`host="db.example"`, `port="5432"`, `dbname="butler"`, `sslmode="require"`, `options="***"`}, []string{"private"},
		},
	} {
		got := SafeLogValue("BFF_DATABASE_URL", tc.value)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Fatalf("redacted connection is missing %q", want)
			}
		}
		for _, private := range tc.private {
			if strings.Contains(got, private) {
				t.Fatal("connection log exposed a private or encoded credential")
			}
		}
	}
}

func TestEndpointLogMasksCredentialsAndEscapesLogLines(t *testing.T) {
	t.Setenv("BFF_MEDIA_PUBLIC_BASE", "http://test-private-user:test-private-pass'word@media.example:8091/private-path-token?access_token=test-private-token")
	t.Setenv("BFF_HTTP_ADDR", "127.0.0.1:8080\nforged-log-line")
	var output bytes.Buffer
	Load().LogStartup(log.New(&output, "", 0))
	got := output.String()
	if strings.Contains(got, "private-") || strings.Contains(got, "\nforged-log-line") || !strings.Contains(got, "media.example:8091") {
		t.Fatal("endpoint redaction leaked credentials, injected a line, or hid its address")
	}
	if got := SafeLogValue("BFF_REDIS_ADDR", "test-private-user:test-private-password@redis.example:6379"); got != "***" {
		t.Fatal("scheme-less endpoint leaked credentials")
	}
}

func TestMalformedSchemeLessEndpointsFailClosed(t *testing.T) {
	for _, name := range []string{"BFF_HTTP_ADDR", "BFF_REDIS_ADDR", "BFF_MEDIA_GRPC", "BFF_MEDIA_PUBLIC_BASE", "BFF_ANALYZER_HTTP"} {
		for _, value := range []string{
			"host:6379#token=test-private-token",
			"host:6379?password=test-private-password",
			"host:6379%3Fpassword=test-private-password",
			"host:6379%23token=test-private-token",
			"test-private-user:test-private-password%40host:6379",
			"host:6379 test-private-password",
			"host:6379\ttest-private-password",
		} {
			if got := SafeLogValue(name, value); got != "***" {
				t.Fatalf("malformed %s endpoint was not masked in full", name)
			}
		}
	}
}
