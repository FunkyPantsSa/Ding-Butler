package config

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// LogStartup prints only the configuration consumed by BFF. It deliberately
// runs before validation so a failed startup still explains its effective
// defaults and configuration sources without exposing credentials.
func (c Config) LogStartup(logger *log.Logger) {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "<unavailable>"
	}
	logger.Printf("[bff] startup pid=%d runtime=%q os=%s arch=%s cwd=%q", os.Getpid(), runtime.Version(), runtime.GOOS, runtime.GOARCH, cwd)
	fields := []struct {
		name, value string
	}{
		{"BFF_HTTP_ADDR", c.HTTPAddr},
		{"BFF_DB_DRIVER", c.DBDriver},
		{"BFF_DATABASE_URL", c.DatabaseURL},
		{"BFF_DB_PATH", c.DBPath},
		{"BFF_REDIS_ADDR", c.RedisAddr},
		{"BFF_REDIS_PASSWORD", c.RedisPassword},
		{"BFF_REDIS_DB", strconv.Itoa(c.RedisDB)},
		{"BFF_EMBEDDED_REDIS", strconv.FormatBool(c.EmbeddedRedis)},
		{"BFF_MEDIA_GRPC", c.MediaGRPC},
		{"BFF_MEDIA_PUBLIC_BASE", c.MediaPublicBase},
		{"BFF_MEDIA_INTERNAL_BASE", c.MediaInternalBase},
		{"BFF_ANALYZER_GRPC", c.AnalyzerGRPC},
		{"BFF_ANALYZER_HTTP", c.AnalyzerHTTP},
		{"BFF_ANALYZER_MODEL_TOKEN", c.AnalyzerModelToken},
		{"BFF_MEDIA_SERVICE_TOKEN", c.MediaServiceTokenValue()},
		{"BFF_ANALYZER_SERVICE_TOKEN", c.AnalyzerServiceTokenValue()},
		{"BFF_MEDIA_SIGN_SECRET", c.MediaSignSecret},
		{"BFF_LIVE_TOKEN_SECRET", c.LiveTokenSecret},
		{"BFF_SESSION_SECRET", c.SessionSecret},
		{"BFF_ADMIN_USER", c.AdminUser},
		{"BFF_AUTH_OPTIONAL", strconv.FormatBool(c.AuthOptional)},
		{"BFF_COOKIE_SECURE", strconv.FormatBool(c.CookieSecure)},
		{"BFF_WEB_DIST", c.WebDistDir},
	}
	for _, field := range fields {
		source, via := "default", ""
		if os.Getenv(field.name) != "" {
			source = "environment"
		}
		if field.name == "BFF_REDIS_DB" && source == "environment" {
			if _, err := strconv.Atoi(os.Getenv(field.name)); err != nil {
				source = "default" // envInt falls back on malformed integers.
			}
		}
		switch field.name {
		case "BFF_ANALYZER_MODEL_TOKEN":
			if c.AnalyzerModelToken == "" && c.SessionSecret != "" {
				field.value = deriveServiceToken(c.SessionSecret, "ding-butler/analyzer-models/v1")
				source, via = "derived", "BFF_SESSION_SECRET"
			}
		case "BFF_MEDIA_SERVICE_TOKEN", "BFF_ANALYZER_SERVICE_TOKEN":
			raw, alias, secret := c.MediaServiceToken, "MEDIA_SERVICE_TOKEN", "BFF_MEDIA_SIGN_SECRET"
			if field.name == "BFF_ANALYZER_SERVICE_TOKEN" {
				raw, alias, secret = c.AnalyzerServiceToken, "ANALYZER_SERVICE_TOKEN", "BFF_SESSION_SECRET"
			}
			if strings.TrimSpace(raw) == "" && field.value != "" {
				source, via = "derived", secret
			} else if source == "default" && os.Getenv(alias) != "" {
				source, via = "environment", alias
			}
		}
		extra := ""
		if via != "" {
			extra = " via=" + via
		}
		logger.Printf("[bff] config %s=%q source=%s%s", field.name, SafeLogValue(field.name, field.value), source, extra)
	}
}

// SafeLogValue formats a single known configuration field. Connection strings
// keep only diagnostic endpoint options; all credentials and unknown URL/DSN
// options are masked. Callers must still use quoted formatting for log values.
func SafeLogValue(name, value string) string {
	if value == "" {
		return "<empty>"
	}
	upper := strings.ToUpper(name)
	for _, sensitive := range []string{"PASSWORD", "SECRET", "TOKEN", "ADMIN_USER"} {
		if strings.Contains(upper, sensitive) {
			return "***"
		}
	}
	if strings.HasSuffix(upper, "DATABASE_URL") {
		return redactDatabaseURL(value)
	}
	if strings.Contains(value, "://") {
		return redactURL(value, false)
	}
	if strings.ContainsAny(value, "@?#% \t\r\n") {
		// Invalid, scheme-less endpoint configuration can still carry userinfo
		// or credential queries/fragments, including encoded delimiters. Hide
		// it in full instead of logging credentials from a configuration error.
		if strings.HasSuffix(upper, "_ADDR") || strings.HasSuffix(upper, "_GRPC") || strings.HasSuffix(upper, "_BASE") || strings.HasSuffix(upper, "_HTTP") {
			return "***"
		}
	}
	return value
}

var publicConnectionOptions = map[string]bool{
	"host": true, "hostaddr": true, "port": true, "dbname": true,
	"sslmode": true, "connect_timeout": true, "target_session_attrs": true,
}

func redactURL(value string, database bool) string {
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" {
		return "<redacted invalid URL>"
	}
	if u.User != nil {
		if _, hasPassword := u.User.Password(); hasPassword {
			u.User = url.UserPassword("***", "***")
		} else {
			u.User = url.User("***")
		}
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "<redacted invalid URL>"
	}
	for key := range query {
		if !database || !publicConnectionOptions[strings.ToLower(key)] {
			query[key] = []string{"***"}
		}
	}
	if !database && u.Path != "" && u.Path != "/" && u.Host != "" {
		// Media and HTTP paths can embed access tokens. Endpoint host/port
		// suffice for connectivity diagnostics; database names remain visible.
		u.Path, u.RawPath = "/***", ""
	} else if !database && u.Host == "" && strings.ContainsAny(u.Path, "@?") {
		return "<redacted endpoint>"
	}
	u.RawQuery = query.Encode()
	u.Fragment, u.RawFragment = "", ""
	return strings.ReplaceAll(u.String(), "%2A%2A%2A", "***")
}

func redactDatabaseURL(value string) string {
	value = strings.TrimSpace(value)
	if lower := strings.ToLower(value); strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		return redactURL(value, true)
	}
	options, ok := parseConnectionOptions(value)
	if !ok {
		return "<redacted connection string>"
	}
	keys := make([]string, 0, len(options))
	for key := range options {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		v := "***"
		if publicConnectionOptions[key] {
			v = options[key]
		}
		parts = append(parts, fmt.Sprintf("%s=%q", key, v))
	}
	return strings.Join(parts, " ")
}

// Parse lib/pq keyword DSNs, including single quotes and backslash escapes.
// Invalid syntax is hidden in full rather than partially redacted.
func parseConnectionOptions(value string) (map[string]string, bool) {
	options := make(map[string]string)
	runes := []rune(value)
	for i := 0; i < len(runes); {
		for i < len(runes) && unicode.IsSpace(runes[i]) {
			i++
		}
		if i == len(runes) {
			break
		}
		start := i
		for i < len(runes) && !unicode.IsSpace(runes[i]) && runes[i] != '=' {
			if !(runes[i] >= 'a' && runes[i] <= 'z' || runes[i] >= 'A' && runes[i] <= 'Z' || runes[i] == '_') {
				return nil, false
			}
			i++
		}
		key := strings.ToLower(string(runes[start:i]))
		for i < len(runes) && unicode.IsSpace(runes[i]) {
			i++
		}
		if key == "" || i == len(runes) || runes[i] != '=' {
			return nil, false
		}
		i++
		for i < len(runes) && unicode.IsSpace(runes[i]) {
			i++
		}
		quoted := i < len(runes) && runes[i] == '\''
		if quoted {
			i++
		}
		var out strings.Builder
		closed := !quoted
		for i < len(runes) {
			c := runes[i]
			i++
			if c == '\\' {
				if i == len(runes) {
					return nil, false
				}
				out.WriteRune(runes[i])
				i++
			} else if quoted && c == '\'' {
				closed = true
				break
			} else if !quoted && unicode.IsSpace(c) {
				break
			} else {
				out.WriteRune(c)
			}
		}
		if !closed || quoted && i < len(runes) && !unicode.IsSpace(runes[i]) {
			return nil, false
		}
		options[key] = out.String()
	}
	return options, len(options) > 0
}
