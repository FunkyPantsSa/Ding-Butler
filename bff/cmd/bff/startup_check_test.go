package main

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/config"
)

func TestInvalidConfigurationStillLogsItsOwnStartupDiagnostics(t *testing.T) {
	for key, value := range map[string]string{
		"BFF_SESSION_SECRET":      "test-private-short-secret",
		"BFF_MEDIA_SIGN_SECRET":   strings.Repeat("m", 32),
		"BFF_LIVE_TOKEN_SECRET":   strings.Repeat("l", 32),
		"BFF_MEDIA_SERVICE_TOKEN": "", "MEDIA_SERVICE_TOKEN": "",
		"BFF_ANALYZER_SERVICE_TOKEN": "", "ANALYZER_SERVICE_TOKEN": "",
		"BFF_DATABASE_URL": "postgres://test-private-user:test-private%40password@db.example:5432/butler?sslmode=require&token=test-private-token",
		"UNRELATED_SECRET": "test-private-unrelated",
	} {
		t.Setenv(key, value)
	}
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	if err := run([]string{"--check"}); err == nil {
		t.Fatal("invalid configuration was accepted")
	}
	got := output.String()
	for _, want := range []string{"[bff] startup pid=", "[bff] config BFF_DATABASE_URL=", "db.example:5432/butler", "configuration validation FAILED"} {
		if !strings.Contains(got, want) {
			t.Fatalf("failed service startup omitted %q", want)
		}
	}
	if strings.Contains(got, "private-") || strings.Contains(got, "private%40") {
		t.Fatal("failed service startup leaked private credentials")
	}
}

func TestStartupCheckDoesNotCreateOrMigrateSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checks.db")
	cfg := config.Config{DBDriver: "sqlite", DBPath: path, EmbeddedRedis: true}
	if err := checkStartup(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("preflight created a missing database")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE fixture (value TEXT)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkStartup(cfg); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("preflight modified the database: %v", err)
	}
}

func TestStartupCheckRejectsCorruptSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(path, []byte("this is not a SQLite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkStartup(config.Config{DBDriver: "sqlite", DBPath: path, EmbeddedRedis: true}); err == nil {
		t.Fatal("preflight accepted a corrupt database")
	}
}

func TestStartupCheckPostgresFailureDoesNotExposeCredentials(t *testing.T) {
	err := checkStartup(config.Config{DBDriver: "postgres", DatabaseURL: "postgres://test-private-user:test-private-password@%zz/db"})
	if err == nil || strings.Contains(err.Error(), "private-") || !strings.Contains(err.Error(), "database FAILED") {
		t.Fatalf("unsafe or missing preflight failure: %v", err)
	}
}

func TestStartupCheckRejectsUnreachableExternalRedis(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	err = checkStartup(config.Config{DBDriver: "sqlite", DBPath: ":memory:", RedisAddr: addr, RedisPassword: "test-private-redis-password"})
	if err == nil || !strings.Contains(err.Error(), "connection refused") || strings.Contains(err.Error(), "private-") {
		t.Fatalf("unsafe or missing Redis failure: %v", err)
	}
}

func TestHTTPBindFailureStopsWorkersAndClosesDependencies(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	redisListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	redisAddr := redisListener.Addr().String()
	redisListener.Close()
	for key, value := range map[string]string{
		"BFF_MEDIA_SIGN_SECRET":   strings.Repeat("m", 32),
		"BFF_LIVE_TOKEN_SECRET":   strings.Repeat("l", 32),
		"BFF_SESSION_SECRET":      strings.Repeat("s", 32),
		"BFF_MEDIA_SERVICE_TOKEN": "", "BFF_ANALYZER_SERVICE_TOKEN": "",
		"MEDIA_SERVICE_TOKEN": "", "ANALYZER_SERVICE_TOKEN": "",
		"BFF_DB_DRIVER": "sqlite", "BFF_DB_PATH": filepath.Join(t.TempDir(), "bff.db"),
		"BFF_HTTP_ADDR":  listener.Addr().String(),
		"BFF_REDIS_ADDR": redisAddr, "BFF_REDIS_PASSWORD": "", "BFF_REDIS_DB": "0", "BFF_EMBEDDED_REDIS": "true",
		"BFF_MEDIA_GRPC": "127.0.0.1:1", "BFF_ANALYZER_GRPC": "127.0.0.1:1",
	} {
		t.Setenv(key, value)
	}
	started := time.Now()
	if err := run(nil); err == nil || !strings.Contains(err.Error(), "HTTP serve failed") {
		t.Fatalf("HTTP bind failure did not exit: %v", err)
	}
	if time.Since(started) > 4*time.Second {
		t.Fatal("workers did not stop promptly after listener failure")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", redisAddr)
	if err == nil {
		conn.Close()
		t.Fatal("embedded Redis remained open after startup failure")
	}
	for key, value := range map[string]string{
		"BFF_HTTP_ADDR":  "http://test-private-user:test-private-pass'word@http.example:8080/private-path",
		"BFF_REDIS_ADDR": "test-private-user:test-private-password@redis.example:6379",
	} {
		t.Run(key+"_invalid_credentials_in_address", func(t *testing.T) {
			t.Setenv(key, value)
			var output bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&output)
			defer log.SetOutput(previous)
			err := run(nil)
			if err == nil {
				t.Fatal("invalid listen address was accepted")
			}
			if strings.Contains(output.String()+err.Error(), "private-") {
				t.Fatal("native startup failure exposed credentials from an invalid endpoint")
			}
		})
	}
}
