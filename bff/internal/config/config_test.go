package config

import (
	"strings"
	"testing"
)

func validTestConfig() Config {
	return Config{
		MediaSignSecret: "test-media-signing-secret-0123456789abcdef",
		LiveTokenSecret: "test-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		SessionSecret:   "test-session-signing-secret-0123456789abcdef",
		AdminUser:       "test-admin",
	}
}

func TestAnalyzerHTTPConfiguration(t *testing.T) {
	t.Setenv("BFF_ANALYZER_HTTP", "")
	if got := Load().AnalyzerHTTP; got != "http://127.0.0.1:8092" {
		t.Fatalf("default analyzer HTTP = %q", got)
	}
	t.Setenv("BFF_ANALYZER_HTTP", "http://analyzer:8092")
	if got := Load().AnalyzerHTTP; got != "http://analyzer:8092" {
		t.Fatalf("configured analyzer HTTP = %q", got)
	}
}

func TestAnalyzerModelTokenConfiguration(t *testing.T) {
	t.Setenv("BFF_ANALYZER_MODEL_TOKEN", "")
	if got := Load().AnalyzerModelToken; got != "" {
		t.Fatal("analyzer model token should default to session-key derivation")
	}
	t.Setenv("BFF_ANALYZER_MODEL_TOKEN", "dedicated-model-token")
	if got := Load().AnalyzerModelToken; got != "dedicated-model-token" {
		t.Fatal("explicit analyzer model token was not loaded")
	}
}

func TestLoadDefaultsRequirePrivateCredentials(t *testing.T) {
	for _, key := range []string{
		"BFF_MEDIA_SIGN_SECRET", "BFF_LIVE_TOKEN_SECRET", "BFF_SESSION_SECRET",
		"BFF_ADMIN_USER", "BFF_AUTH_OPTIONAL",
	} {
		t.Setenv(key, "")
	}
	cfg := Load()
	if cfg.AuthOptional {
		t.Fatal("authentication must be required by default")
	}
	if cfg.MediaSignSecret != "" || cfg.LiveTokenSecret != "" || cfg.SessionSecret != "" {
		t.Fatal("credentials must not have public fallback values")
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("unconfigured startup credentials must be rejected")
	}
}

func TestLoadConfiguredCredentialsValidate(t *testing.T) {
	want := validTestConfig()
	t.Setenv("BFF_MEDIA_SIGN_SECRET", want.MediaSignSecret)
	t.Setenv("BFF_LIVE_TOKEN_SECRET", want.LiveTokenSecret)
	t.Setenv("BFF_SESSION_SECRET", want.SessionSecret)
	t.Setenv("BFF_ADMIN_USER", want.AdminUser)
	t.Setenv("BFF_AUTH_OPTIONAL", "false")
	if err := Load().Validate(); err != nil {
		t.Fatalf("configured credentials rejected: %v", err)
	}
}

func TestValidateRejectsInvalidSecretsWithoutEchoingValues(t *testing.T) {
	fields := []struct {
		name string
		set  func(*Config, string)
	}{
		{"BFF_MEDIA_SIGN_SECRET", func(c *Config, value string) { c.MediaSignSecret = value }},
		{"BFF_LIVE_TOKEN_SECRET", func(c *Config, value string) { c.LiveTokenSecret = value }},
		{"BFF_SESSION_SECRET", func(c *Config, value string) { c.SessionSecret = value }},
	}
	values := []struct{ name, value string }{
		{"empty", ""},
		{"short", "test-short-secret"},
		{"below-minimum", strings.Repeat("t", 31)},
		{"padded", "  test-short-secret  "},
		{"change-placeholder", "change-me-" + strings.Repeat("test-", 8)},
		{"replace-placeholder", "REPLACE-ME-" + strings.Repeat("test-", 8)},
	}
	for _, field := range fields {
		for _, value := range values {
			t.Run(field.name+"/"+value.name, func(t *testing.T) {
				cfg := validTestConfig()
				field.set(&cfg, value.value)
				err := cfg.Validate()
				if err == nil || !strings.Contains(err.Error(), field.name) {
					t.Fatal("expected an error identifying the invalid variable")
				}
				if value.value != "" && strings.Contains(err.Error(), value.value) {
					t.Fatal("validation error disclosed a credential value")
				}
			})
		}
	}
}

func TestValidateRequiresAdminCredentialsWhenAuthenticationEnabled(t *testing.T) {
	cfg := validTestConfig()
	cfg.AdminUser = " \t "
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "BFF_ADMIN_USER") {
		t.Fatal("blank administrator username must be rejected")
	}
}

func TestOptionalAuthenticationStillRequiresSigningSecrets(t *testing.T) {
	cfg := validTestConfig()
	cfg.AuthOptional, cfg.AdminUser = true, ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("explicit demonstration mode should not require administrator credentials: %v", err)
	}
	cfg.SessionSecret = ""
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "BFF_SESSION_SECRET") {
		t.Fatal("demonstration mode must still require signing secrets")
	}
}

func TestDatabaseConfiguration(t *testing.T) {
	cfg := validTestConfig()
	cfg.DBDriver = "postgres"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "BFF_DATABASE_URL") {
		t.Fatal("PostgreSQL must require an explicit URL")
	}
	cfg.DatabaseURL = "postgres://example.invalid/database"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.DBDriver = "unknown"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "BFF_DB_DRIVER") {
		t.Fatal("unknown driver accepted")
	}
	t.Setenv("BFF_DB_DRIVER", "pgsql")
	t.Setenv("BFF_DATABASE_URL", cfg.DatabaseURL)
	loaded := Load()
	if loaded.DBDriver != "pgsql" || loaded.DatabaseURL != cfg.DatabaseURL {
		t.Fatal("database environment variables not loaded")
	}
}
