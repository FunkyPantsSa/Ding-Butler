package config

import (
	"log"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode"
)

type startupSetting struct {
	name, value string
	secret      bool
	integer     bool
	source, via string
}

// SafeStartupValue also protects targets in listener/dependency startup logs.
func SafeStartupValue(name, value string) string {
	if value == "" {
		return "<empty>"
	}
	if strings.Contains(name, "SECRET") || strings.Contains(name, "TOKEN") || strings.Contains(name, "PASSWORD") || strings.HasSuffix(name, "_KEY") {
		return "***"
	}
	if name == "MEDIA_DATABASE_URL" {
		return safeDatabaseSetting(value)
	}
	return safeURLSetting(value)
}

// LogStartup reports only this service's effective configuration, never the
// process environment or a formatted Config containing private credentials.
func (c Config) LogStartup(logger *log.Logger) {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "<unavailable>"
	}
	logger.Printf("[media] startup pid=%d runtime=%s/%s/%s cwd=%q", os.Getpid(), runtime.Version(), runtime.GOOS, runtime.GOARCH, cwd)
	settings := []startupSetting{
		{name: "MEDIA_GRPC_ADDR", value: c.GRPCAddr},
		{name: "MEDIA_HTTP_ADDR", value: c.HTTPAddr},
		{name: "MEDIA_DB_DRIVER", value: c.DBDriver},
		{name: "MEDIA_DATABASE_URL", value: c.DatabaseURL},
		{name: "MEDIA_DB_PATH", value: c.DBPath},
		{name: "MEDIA_GO2RTC_BIN", value: c.Go2RTCBin},
		{name: "MEDIA_GO2RTC_API", value: c.Go2RTCAPI},
		{name: "MEDIA_INTERNAL_RTSP", value: c.InternalRTSPAddr},
		{name: "MEDIA_ADVERTISED_RTSP_BASE", value: c.AdvertisedRTSPBase},
		{name: "MEDIA_WEBRTC_ADDR", value: c.WebRTCAddr},
		{name: "MEDIA_RECORD_DIR", value: c.RecordDir},
		{name: "MEDIA_SNAPSHOT_DIR", value: c.SnapshotDir},
		{name: "MEDIA_CLIP_DIR", value: c.ClipDir},
		{name: "MEDIA_RECORD_SEGMENT_SEC", value: strconv.Itoa(c.SegmentSec), integer: true},
		{name: "MEDIA_RECORD_RETAIN_MIN", value: strconv.Itoa(c.RetainMinutes), integer: true},
		{name: "MEDIA_RECORD_ARCHIVE_RETAIN_DAYS", value: strconv.Itoa(c.ArchiveRetainDays), integer: true},
		{name: "MEDIA_FFMPEG_BIN", value: c.FFmpegBin},
		{name: "MEDIA_SIGN_SECRET", value: c.SignSecret, secret: true},
		{name: "MEDIA_LIVE_TOKEN_SECRET", value: c.LiveTokenSecret, secret: true},
		{name: "MEDIA_SERVICE_TOKEN", value: c.MediaServiceTokenValue(), secret: true},
		{name: "MEDIA_ANALYZER_SERVICE_TOKEN", value: c.AnalyzerServiceToken, secret: true},
		{name: "MEDIA_ONVIF_BASE", value: c.ONVIFBase},
		{name: "MEDIA_MI_CREDS_PATH", value: c.MiCredsPath},
		{name: "MEDIA_MI_CREDS_KEY", value: c.MiCredsKey, secret: true},
		{name: "MEDIA_MOCK_FALLBACK", value: strconv.FormatBool(c.MockFallback)},
		{name: "MEDIA_PUBLIC_BASE", value: c.PublicBaseURL},
		{name: "MEDIA_ANALYZER_HTTP", value: c.AnalyzerHTTPBase},
		{name: "MEDIA_STORAGE", value: c.MediaStorageDriver},
		{name: "MEDIA_S3_ENDPOINT", value: c.MediaS3Endpoint},
		{name: "MEDIA_S3_BUCKET", value: c.MediaS3Bucket},
		{name: "MEDIA_S3_REGION", value: c.MediaS3Region},
		{name: "MEDIA_S3_ACCESS_KEY", value: c.MediaS3AccessKey, secret: true},
		{name: "MEDIA_S3_SECRET_KEY", value: c.MediaS3SecretKey, secret: true},
		{name: "MEDIA_S3_PREFIX", value: c.MediaS3Prefix},
		{name: "MEDIA_S3_SECURE", value: strconv.FormatBool(c.MediaS3Secure)},
	}
	for _, setting := range settings {
		setting.source = "default"
		if value := os.Getenv(setting.name); value != "" {
			setting.source = "environment"
			if setting.integer {
				if _, err := strconv.Atoi(value); err != nil {
					setting.source = "default"
				}
			}
		}
		switch setting.name {
		case "MEDIA_SERVICE_TOKEN":
			if strings.TrimSpace(c.ServiceToken) == "" && setting.value != "" {
				setting.source, setting.via = "derived", "MEDIA_SIGN_SECRET"
			}
		case "MEDIA_MI_CREDS_KEY":
			if os.Getenv(setting.name) == "" && setting.value != "" {
				setting.source, setting.via = "derived", "MEDIA_SIGN_SECRET"
			}
		case "MEDIA_ANALYZER_SERVICE_TOKEN":
			if os.Getenv(setting.name) == "" {
				if os.Getenv("ANALYZER_SERVICE_TOKEN") != "" {
					setting.source, setting.via = "environment", "ANALYZER_SERVICE_TOKEN"
				} else if setting.value != "" {
					setting.source, setting.via = "derived", "BFF_SESSION_SECRET"
				}
			}
		}
		value := setting.value
		switch {
		case value == "":
			value = "<empty>"
		case setting.secret:
			value = "***"
		case setting.name == "MEDIA_DATABASE_URL":
			value = safeDatabaseSetting(value)
		default:
			value = safeURLSetting(value)
		}
		if setting.via != "" {
			logger.Printf("[media] config %s=%q source=%s via=%s", setting.name, value, setting.source, setting.via)
		} else {
			logger.Printf("[media] config %s=%q source=%s", setting.name, value, setting.source)
		}
	}
}

var startupURLPattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s<>"']+`)
var startupURLSchemePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
var startupConnectionKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func safeURLSetting(value string) string {
	if startupURLSchemePattern.MatchString(value) {
		return safeSingleURL(value)
	}
	// Bare endpoints/paths containing URL delimiters are ambiguous. Do not
	// expose a credential suffix by only parsing or redacting one fragment.
	decoded := value
	for attempt := 0; attempt < 4; attempt++ {
		if strings.ContainsAny(decoded, "?#") || attempt > 0 && strings.Contains(decoded, "@") {
			return "<redacted ambiguous address or path>"
		}
		next, err := url.PathUnescape(decoded)
		if err != nil || next == decoded {
			break
		}
		decoded = next
	}
	if strings.Contains(value, "@") {
		if strings.ContainsAny(value, " \t\r\n") {
			return "<redacted ambiguous address or path>"
		}
		return strings.TrimPrefix(safeSingleURL("redacted://"+value), "redacted://")
	}
	return startupURLPattern.ReplaceAllStringFunc(value, safeSingleURL)
}

func safeSingleURL(value string) string {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return "<redacted invalid URL>"
	}
	userinfo := ""
	if parsed.User != nil {
		userinfo = "***:***@"
	}
	path := parsed.EscapedPath()
	if parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" && path != "" && path != "/" {
		path = "/***"
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return "<redacted invalid URL>"
	}
	for key, values := range query {
		for index, value := range values {
			if !publicConnectionOption(key, value) {
				values[index] = "***"
			}
		}
	}
	result := parsed.Scheme + "://" + userinfo + parsed.Host + path
	if len(query) > 0 {
		result += "?" + query.Encode()
	}
	if parsed.Fragment != "" {
		result += "#***"
	}
	return result
}

func publicConnectionOption(key, value string) bool {
	if key == "sslmode" {
		switch value {
		case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
			return true
		}
	}
	if key == "connect_timeout" {
		seconds, err := strconv.Atoi(value)
		return err == nil && seconds >= 0
	}
	return false
}

func safeDatabaseSetting(value string) string {
	if startupURLSchemePattern.MatchString(value) {
		return safeURLSetting(value)
	}
	// Parse lib/pq keyword DSNs with its single-quote and backslash rules.
	// Malformed input is fully hidden rather than trying to redact fragments.
	var output []string
	for len(strings.TrimSpace(value)) > 0 {
		value = strings.TrimLeftFunc(value, unicode.IsSpace)
		end := strings.IndexFunc(value, func(r rune) bool { return r == '=' || unicode.IsSpace(r) })
		if end <= 0 {
			return "<redacted invalid connection string>"
		}
		key := value[:end]
		if !startupConnectionKeyPattern.MatchString(key) {
			return "<redacted invalid connection string>"
		}
		value = strings.TrimLeftFunc(value[end:], unicode.IsSpace)
		if !strings.HasPrefix(value, "=") {
			return "<redacted invalid connection string>"
		}
		value = strings.TrimLeftFunc(value[1:], unicode.IsSpace)
		quoted := strings.HasPrefix(value, "'")
		if quoted {
			value = value[1:]
		}
		var field strings.Builder
		closed := !quoted
		for len(value) > 0 {
			char := value[0]
			value = value[1:]
			if char == '\\' {
				if len(value) == 0 {
					return "<redacted invalid connection string>"
				}
				field.WriteByte(value[0])
				value = value[1:]
			} else if quoted && char == '\'' {
				closed = true
				if len(value) > 0 && !unicode.IsSpace(rune(value[0])) {
					return "<redacted invalid connection string>"
				}
				break
			} else if !quoted && unicode.IsSpace(rune(char)) {
				break
			} else {
				field.WriteByte(char)
			}
		}
		if !closed {
			return "<redacted invalid connection string>"
		}
		shown := "***"
		switch key {
		case "host", "hostaddr", "port", "dbname":
			shown = safeURLSetting(field.String())
		case "sslmode", "connect_timeout":
			if publicConnectionOption(key, field.String()) {
				shown = field.String()
			}
		}
		output = append(output, key+"="+strconv.Quote(shown))
	}
	if len(output) == 0 {
		return "<redacted invalid connection string>"
	}
	return strings.Join(output, " ")
}
