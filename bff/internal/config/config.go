package config

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	HTTPAddr             string
	DBDriver             string
	DatabaseURL          string
	DBPath               string
	RedisAddr            string
	RedisPassword        string
	RedisDB              int
	EmbeddedRedis        bool
	MediaGRPC            string
	MediaPublicBase      string
	ConsolePublicBase    string
	MediaInternalBase    string
	AnalyzerGRPC         string
	AnalyzerHTTP         string
	AnalyzerModelToken   string
	MediaServiceToken    string
	AnalyzerServiceToken string
	MediaSignSecret      string
	LiveTokenSecret      string
	SessionSecret        string
	AdminUser            string
	AuthOptional         bool
	CookieSecure         bool
	WebDistDir           string
}

func Load() Config {
	return Config{
		HTTPAddr:             envOr("BFF_HTTP_ADDR", "127.0.0.1:8080"),
		DBDriver:             envOr("BFF_DB_DRIVER", "sqlite"),
		DatabaseURL:          envOr("BFF_DATABASE_URL", ""),
		DBPath:               envOr("BFF_DB_PATH", "./data/mibutler.db"),
		RedisAddr:            envOr("BFF_REDIS_ADDR", "127.0.0.1:6379"),
		RedisPassword:        envOr("BFF_REDIS_PASSWORD", ""),
		RedisDB:              envInt("BFF_REDIS_DB", 0),
		EmbeddedRedis:        envBool("BFF_EMBEDDED_REDIS", true),
		MediaGRPC:            envOr("BFF_MEDIA_GRPC", "127.0.0.1:9091"),
		MediaPublicBase:      envOr("BFF_MEDIA_PUBLIC_BASE", "http://127.0.0.1:8091"),
		ConsolePublicBase:    envOr("BFF_CONSOLE_PUBLIC_BASE", ""),
		MediaInternalBase:    envOr("BFF_MEDIA_INTERNAL_BASE", "http://127.0.0.1:8091"),
		AnalyzerGRPC:         envOr("BFF_ANALYZER_GRPC", "127.0.0.1:9092"),
		AnalyzerHTTP:         envOr("BFF_ANALYZER_HTTP", "http://127.0.0.1:8092"),
		AnalyzerModelToken:   envOr("BFF_ANALYZER_MODEL_TOKEN", ""),
		MediaServiceToken:    envOr("BFF_MEDIA_SERVICE_TOKEN", os.Getenv("MEDIA_SERVICE_TOKEN")),
		AnalyzerServiceToken: envOr("BFF_ANALYZER_SERVICE_TOKEN", os.Getenv("ANALYZER_SERVICE_TOKEN")),
		MediaSignSecret:      envOr("BFF_MEDIA_SIGN_SECRET", ""),
		LiveTokenSecret:      envOr("BFF_LIVE_TOKEN_SECRET", ""),
		SessionSecret:        envOr("BFF_SESSION_SECRET", ""),
		AdminUser:            envOr("BFF_ADMIN_USER", "admin"),
		AuthOptional:         envBool("BFF_AUTH_OPTIONAL", false),
		CookieSecure:         envBool("BFF_COOKIE_SECURE", false),
		WebDistDir:           envOr("BFF_WEB_DIST", "./web/dist"),
	}
}

// Validate rejects unsafe startup credentials without including their values in errors.
func (c Config) Validate() error {
	secrets := []struct{ name, value string }{
		{"BFF_MEDIA_SIGN_SECRET", c.MediaSignSecret},
		{"BFF_LIVE_TOKEN_SECRET", c.LiveTokenSecret},
		{"BFF_SESSION_SECRET", c.SessionSecret},
	}
	for _, secret := range []struct{ name, value string }{
		{"BFF_MEDIA_SERVICE_TOKEN", c.MediaServiceToken},
		{"BFF_ANALYZER_SERVICE_TOKEN", c.AnalyzerServiceToken},
	} {
		if secret.value != "" {
			secrets = append(secrets, secret)
		}
	}
	for _, secret := range secrets {
		value := strings.TrimSpace(secret.value)
		lower := strings.ToLower(value)
		if len(value) < 32 || strings.HasPrefix(lower, "change-me") || strings.HasPrefix(lower, "replace-me") {
			return fmt.Errorf("%s must contain at least 32 characters and must not use a placeholder", secret.name)
		}
	}
	if !c.AuthOptional {
		if strings.TrimSpace(c.AdminUser) == "" {
			return fmt.Errorf("BFF_ADMIN_USER must not be empty when BFF_AUTH_OPTIONAL=false")
		}
	}
	switch strings.ToLower(strings.TrimSpace(c.DBDriver)) {
	case "", "sqlite", "sqlite3":
	case "postgres", "postgresql", "pgsql":
		if strings.TrimSpace(c.DatabaseURL) == "" {
			return fmt.Errorf("BFF_DATABASE_URL is required for PostgreSQL")
		}
	default:
		return fmt.Errorf("BFF_DB_DRIVER must be sqlite or postgres")
	}

	return nil
}

// Service tokens use distinct derivation contexts so no signing key is sent on
// the wire, while existing private configurations continue to work.
func (c Config) MediaServiceTokenValue() string {
	if token := strings.TrimSpace(c.MediaServiceToken); token != "" {
		return token
	}
	return deriveServiceToken(c.MediaSignSecret, "ding-butler/media-service/v1")
}

func (c Config) AnalyzerServiceTokenValue() string {
	if token := strings.TrimSpace(c.AnalyzerServiceToken); token != "" {
		return token
	}
	return deriveServiceToken(c.SessionSecret, "ding-butler/analyzer-service/v1")
}

func deriveServiceToken(secret, purpose string) string {
	if secret == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(purpose))
	return hex.EncodeToString(mac.Sum(nil))
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envBool(k string, def bool) bool {
	if v := os.Getenv(k); v != "" {
		return v == "1" || v == "true" || v == "TRUE"
	}
	return def
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
