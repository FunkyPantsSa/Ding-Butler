package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	HTTPAddr           string
	DBDriver           string
	DatabaseURL        string
	DBPath             string
	RedisAddr          string
	RedisPassword      string
	RedisDB            int
	EmbeddedRedis      bool
	MediaGRPC          string
	MediaPublicBase    string
	MediaInternalBase  string
	AnalyzerGRPC       string
	AnalyzerHTTP       string
	AnalyzerModelToken string
	MediaSignSecret    string
	LiveTokenSecret    string
	SessionSecret      string
	AdminUser          string
	AuthOptional       bool
	WebDistDir         string
}

func Load() Config {
	return Config{
		HTTPAddr:           envOr("BFF_HTTP_ADDR", ":8080"),
		DBDriver:           envOr("BFF_DB_DRIVER", "sqlite"),
		DatabaseURL:        envOr("BFF_DATABASE_URL", ""),
		DBPath:             envOr("BFF_DB_PATH", "./data/mibutler.db"),
		RedisAddr:          envOr("BFF_REDIS_ADDR", "127.0.0.1:6379"),
		RedisPassword:      envOr("BFF_REDIS_PASSWORD", ""),
		RedisDB:            envInt("BFF_REDIS_DB", 0),
		EmbeddedRedis:      envBool("BFF_EMBEDDED_REDIS", true),
		MediaGRPC:          envOr("BFF_MEDIA_GRPC", "127.0.0.1:9091"),
		MediaPublicBase:    envOr("BFF_MEDIA_PUBLIC_BASE", "http://127.0.0.1:8091"),
		MediaInternalBase:  envOr("BFF_MEDIA_INTERNAL_BASE", "http://127.0.0.1:8091"),
		AnalyzerGRPC:       envOr("BFF_ANALYZER_GRPC", "127.0.0.1:9092"),
		AnalyzerHTTP:       envOr("BFF_ANALYZER_HTTP", "http://127.0.0.1:8092"),
		AnalyzerModelToken: envOr("BFF_ANALYZER_MODEL_TOKEN", ""),
		MediaSignSecret:    envOr("BFF_MEDIA_SIGN_SECRET", ""),
		LiveTokenSecret:    envOr("BFF_LIVE_TOKEN_SECRET", ""),
		SessionSecret:      envOr("BFF_SESSION_SECRET", ""),
		AdminUser:          envOr("BFF_ADMIN_USER", "admin"),
		AuthOptional:       envBool("BFF_AUTH_OPTIONAL", false),
		WebDistDir:         envOr("BFF_WEB_DIST", "./web/dist"),
	}
}

// Validate rejects unsafe startup credentials without including their values in errors.
func (c Config) Validate() error {
	for _, secret := range []struct{ name, value string }{
		{"BFF_MEDIA_SIGN_SECRET", c.MediaSignSecret},
		{"BFF_LIVE_TOKEN_SECRET", c.LiveTokenSecret},
		{"BFF_SESSION_SECRET", c.SessionSecret},
	} {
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
