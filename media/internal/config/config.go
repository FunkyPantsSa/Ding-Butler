package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	GRPCAddr           string
	HTTPAddr           string
	DBDriver           string
	DatabaseURL        string
	DBPath             string
	Go2RTCBin          string
	Go2RTCAPI          string
	InternalRTSPAddr   string
	AdvertisedRTSPBase string
	WebRTCAddr         string
	RecordDir          string
	SnapshotDir        string
	ClipDir            string
	SegmentSec         int
	RetainMinutes      int
	FFmpegBin          string
	SignSecret         string
	LiveTokenSecret    string
	ONVIFBase          string
	MiCredsPath        string
	MiCredsKey         string
	MockFallback       bool
	PublicBaseURL      string
	AnalyzerHTTPBase   string
	MediaStorageDriver string
	MediaS3Endpoint    string
	MediaS3Bucket      string
	MediaS3Region      string
	MediaS3AccessKey   string
	MediaS3SecretKey   string
	MediaS3Prefix      string
	MediaS3Secure      bool
}

func Load() Config {
	return Config{
		GRPCAddr:           envOr("MEDIA_GRPC_ADDR", ":9091"),
		HTTPAddr:           envOr("MEDIA_HTTP_ADDR", ":8091"),
		DBDriver:           envOr("MEDIA_DB_DRIVER", "sqlite"),
		DatabaseURL:        envOr("MEDIA_DATABASE_URL", ""),
		DBPath:             envOr("MEDIA_DB_PATH", "./data/mibutler.db"),
		Go2RTCBin:          envOr("MEDIA_GO2RTC_BIN", ""),
		Go2RTCAPI:          envOr("MEDIA_GO2RTC_API", ":1984"),
		InternalRTSPAddr:   envOr("MEDIA_INTERNAL_RTSP", ":8554"),
		AdvertisedRTSPBase: envOr("MEDIA_ADVERTISED_RTSP_BASE", ""),
		WebRTCAddr:         envOr("MEDIA_WEBRTC_ADDR", ":8555"),
		RecordDir:          envOr("MEDIA_RECORD_DIR", "./data/segments"),
		SnapshotDir:        envOr("MEDIA_SNAPSHOT_DIR", "./data/snapshots"),
		ClipDir:            envOr("MEDIA_CLIP_DIR", "./data/clips"),
		SegmentSec:         envInt("MEDIA_RECORD_SEGMENT_SEC", 5),
		RetainMinutes:      envInt("MEDIA_RECORD_RETAIN_MIN", 120),
		FFmpegBin:          envOr("MEDIA_FFMPEG_BIN", ""),
		SignSecret:         envOr("MEDIA_SIGN_SECRET", ""),
		LiveTokenSecret:    envOr("MEDIA_LIVE_TOKEN_SECRET", ""),
		ONVIFBase:          envOr("MEDIA_ONVIF_BASE", "http://127.0.0.1:8891"),
		MiCredsPath:        envOr("MEDIA_MI_CREDS_PATH", "./data/mi_creds.json"),
		MiCredsKey:         envOr("MEDIA_MI_CREDS_KEY", os.Getenv("MEDIA_SIGN_SECRET")),
		MockFallback:       envBool("MEDIA_MOCK_FALLBACK", true),
		PublicBaseURL:      envOr("MEDIA_PUBLIC_BASE", "http://127.0.0.1:8091"),
		AnalyzerHTTPBase:   envOr("MEDIA_ANALYZER_HTTP", "http://127.0.0.1:8092"),

		MediaStorageDriver: envOr("MEDIA_STORAGE", ""),
		MediaS3Endpoint:    envOr("MEDIA_S3_ENDPOINT", ""),
		MediaS3Bucket:      envOr("MEDIA_S3_BUCKET", ""),
		MediaS3Region:      envOr("MEDIA_S3_REGION", "us-east-1"),
		MediaS3AccessKey:   envOr("MEDIA_S3_ACCESS_KEY", ""),
		MediaS3SecretKey:   envOr("MEDIA_S3_SECRET_KEY", ""),
		MediaS3Prefix:      envOr("MEDIA_S3_PREFIX", ""),
		MediaS3Secure:      envBool("MEDIA_S3_SECURE", true),
	}
}

// Validate rejects unsafe startup credentials without including their values in errors.
func (c Config) Validate() error {
	secrets := []struct{ name, value string }{
		{"MEDIA_SIGN_SECRET", c.SignSecret},
		{"MEDIA_LIVE_TOKEN_SECRET", c.LiveTokenSecret},
	}
	if c.MiCredsKey != "" {
		secrets = append(secrets, struct{ name, value string }{"MEDIA_MI_CREDS_KEY", c.MiCredsKey})
	}
	for _, secret := range secrets {
		value := strings.TrimSpace(secret.value)
		lower := strings.ToLower(value)
		if len(value) < 32 || strings.HasPrefix(lower, "change-me") || strings.HasPrefix(lower, "replace-me") {
			return fmt.Errorf("%s must contain at least 32 characters and must not use a placeholder", secret.name)
		}
	}
	switch strings.ToLower(strings.TrimSpace(c.DBDriver)) {
	case "", "sqlite", "sqlite3":
	case "postgres", "postgresql", "pgsql":
		if strings.TrimSpace(c.DatabaseURL) == "" {
			return fmt.Errorf("MEDIA_DATABASE_URL is required for PostgreSQL")
		}
	default:
		return fmt.Errorf("MEDIA_DB_DRIVER must be sqlite or postgres")
	}

	return nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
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

func envBool(k string, def bool) bool {
	if v := os.Getenv(k); v != "" {
		return v == "1" || v == "true" || v == "TRUE"
	}
	return def
}
