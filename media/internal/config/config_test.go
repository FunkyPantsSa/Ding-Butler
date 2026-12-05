package config

import (
	"strings"
	"testing"
)

func validTestConfig() Config {
	return Config{
		SignSecret:      "test-media-signing-secret-0123456789abcdef",
		LiveTokenSecret: "test-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
}

func TestLoadDefaultsRequirePrivateCredentials(t *testing.T) {
	t.Setenv("MEDIA_SIGN_SECRET", "")
	t.Setenv("MEDIA_LIVE_TOKEN_SECRET", "")
	cfg := Load()
	if cfg.SignSecret != "" || cfg.LiveTokenSecret != "" {
		t.Fatal("credentials must not have public fallback values")
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("unconfigured startup credentials must be rejected")
	}
}

func TestLoadConfiguredCredentialsValidate(t *testing.T) {
	want := validTestConfig()
	t.Setenv("MEDIA_SIGN_SECRET", want.SignSecret)
	t.Setenv("MEDIA_LIVE_TOKEN_SECRET", want.LiveTokenSecret)
	if err := Load().Validate(); err != nil {
		t.Fatalf("configured credentials rejected: %v", err)
	}
}

func TestValidateRejectsInvalidSecretsWithoutEchoingValues(t *testing.T) {
	fields := []struct {
		name string
		set  func(*Config, string)
	}{
		{"MEDIA_SIGN_SECRET", func(c *Config, value string) { c.SignSecret = value }},
		{"MEDIA_LIVE_TOKEN_SECRET", func(c *Config, value string) { c.LiveTokenSecret = value }},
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

func TestValidateMinimumCredentialLengths(t *testing.T) {
	cfg := Config{
		SignSecret:      strings.Repeat("test", 8),
		LiveTokenSecret: strings.Repeat("test", 8),
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("minimum credential lengths should be accepted: %v", err)
	}
}

func TestDatabaseConfiguration(t *testing.T) {
	cfg := validTestConfig()
	cfg.DBDriver = "postgres"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "MEDIA_DATABASE_URL") {
		t.Fatal("PostgreSQL must require an explicit URL")
	}
	cfg.DatabaseURL = "postgres://example.invalid/database"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.DBDriver = "unknown"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "MEDIA_DB_DRIVER") {
		t.Fatal("unknown driver accepted")
	}
	t.Setenv("MEDIA_DB_DRIVER", "pgsql")
	t.Setenv("MEDIA_DATABASE_URL", cfg.DatabaseURL)
	loaded := Load()
	if loaded.DBDriver != "pgsql" || loaded.DatabaseURL != cfg.DatabaseURL {
		t.Fatal("database environment variables not loaded")
	}
}

func TestMiCredentialsEncryptionKeyConfiguration(t *testing.T) {
	want := validTestConfig()
	t.Setenv("MEDIA_SIGN_SECRET", want.SignSecret)
	t.Setenv("MEDIA_LIVE_TOKEN_SECRET", want.LiveTokenSecret)
	t.Setenv("MEDIA_MI_CREDS_KEY", "")
	if got := Load(); got.MiCredsKey != want.SignSecret {
		t.Fatal("unset Xiaomi key must use the media signing secret")
	}
	key := "test-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	t.Setenv("MEDIA_MI_CREDS_KEY", key)
	got := Load()
	if got.MiCredsKey != key {
		t.Fatal("independent Xiaomi encryption key was not loaded")
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("valid Xiaomi key rejected: %v", err)
	}
	for _, value := range []string{"short", strings.Repeat("a", 31), "change-me-" + strings.Repeat("a", 32), "REPLACE-ME-" + strings.Repeat("a", 32)} {
		got.MiCredsKey = value
		err := got.Validate()
		if err == nil || !strings.Contains(err.Error(), "MEDIA_MI_CREDS_KEY") {
			t.Fatal("invalid Xiaomi key must identify the configuration variable")
		}
		if strings.Contains(err.Error(), value) {
			t.Fatal("Xiaomi key validation disclosed the secret")
		}
	}
}
