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

func TestServiceTokenDerivationAndOverrides(t *testing.T) {
	const secret = "test-shared-secret-0123456789abcdef"
	cfg := Config{MediaSignSecret: secret, SessionSecret: secret}
	media, analyzer := cfg.MediaServiceTokenValue(), cfg.AnalyzerServiceTokenValue()
	if media != "f7168c740a02c277bca5b1758e4c15849a3ec8fdd5797d52469e6b3e86504249" || analyzer != "ca43e1b8828bfbb56aa7659d67b88c24103af653045369367648d99309f5d5cf" {
		t.Fatal("service credential derivation is incompatible with the shared service protocol")
	}
	if len(media) != 64 || len(analyzer) != 64 || media == analyzer || media == secret || analyzer == secret {
		t.Fatal("service credentials must be separate from each other and their signing keys")
	}
	if (Config{}).MediaServiceTokenValue() != "" || (Config{}).AnalyzerServiceTokenValue() != "" {
		t.Fatal("empty keys must not produce usable credentials")
	}
	t.Setenv("BFF_MEDIA_SERVICE_TOKEN", "configured-media-token-0123456789abcdef")
	t.Setenv("BFF_ANALYZER_SERVICE_TOKEN", "configured-analyzer-token-0123456789abcdef")
	loaded := Load()
	if loaded.MediaServiceTokenValue() != "configured-media-token-0123456789abcdef" || loaded.AnalyzerServiceTokenValue() != "configured-analyzer-token-0123456789abcdef" {
		t.Fatal("explicit service tokens were not loaded")
	}
	t.Setenv("BFF_MEDIA_SERVICE_TOKEN", "")
	t.Setenv("BFF_ANALYZER_SERVICE_TOKEN", "")
	t.Setenv("MEDIA_SERVICE_TOKEN", "shared-media-token-0123456789abcdef")
	t.Setenv("ANALYZER_SERVICE_TOKEN", "shared-analyzer-token-0123456789abcdef")
	loaded = Load()
	if loaded.MediaServiceTokenValue() != "shared-media-token-0123456789abcdef" || loaded.AnalyzerServiceTokenValue() != "shared-analyzer-token-0123456789abcdef" {
		t.Fatal("shared service credential overrides were not loaded")
	}
	for _, field := range []string{"media", "analyzer"} {
		invalid := validTestConfig()
		if field == "media" {
			invalid.MediaServiceToken = "weak"
		} else {
			invalid.AnalyzerServiceToken = "weak"
		}
		if err := invalid.Validate(); err == nil {
			t.Fatal("weak explicit service credential accepted")
		}
	}
}

func TestCookieSecurityAndListenerConfiguration(t *testing.T) {
	t.Setenv("BFF_COOKIE_SECURE", "")
	t.Setenv("BFF_HTTP_ADDR", "")
	if cfg := Load(); cfg.CookieSecure || cfg.HTTPAddr != "127.0.0.1:8080" {
		t.Fatal("unsafe default listener or unexpected cookie mode")
	}
	t.Setenv("BFF_COOKIE_SECURE", "true")
	t.Setenv("BFF_HTTP_ADDR", "0.0.0.0:8080")
	if cfg := Load(); !cfg.CookieSecure || cfg.HTTPAddr != "0.0.0.0:8080" {
		t.Fatal("explicit proxy deployment configuration not loaded")
	}
}
