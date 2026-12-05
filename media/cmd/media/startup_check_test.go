package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"flag"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/lib/pq"
)

func TestStartupSQLiteCheckDoesNotInitializeOrMigrate(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing", "database.db")
	if err := checkStartupDatabase(context.Background(), config.Config{DBDriver: "sqlite", DBPath: missing}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(missing)); !os.IsNotExist(err) {
		t.Fatal("preflight created a database directory")
	}

	path := filepath.Join(t.TempDir(), "existing.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE fixture (id INTEGER PRIMARY KEY, value TEXT); INSERT INTO fixture VALUES (1, 'unchanged')"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkStartupDatabase(context.Background(), config.Config{DBDriver: "sqlite", DBPath: path}); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("database preflight modified an existing database")
	}
}

func TestStartupSQLiteCheckDetectsCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(path, []byte("this is not a SQLite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkStartupDatabase(context.Background(), config.Config{DBDriver: "sqlite", DBPath: path}); err == nil {
		t.Fatal("preflight accepted a corrupt SQLite database")
	}
}

func TestStartupPostgresCheckReportsRefusedWithoutCredentials(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	dsn := (&url.URL{Scheme: "postgres", User: url.UserPassword("test-private-user", "test-private-password"), Host: address, Path: "/private-db", RawQuery: "sslmode=disable"}).String()
	err = checkStartupDatabase(context.Background(), config.Config{DBDriver: "postgres", DatabaseURL: dsn})
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("expected a connection-refused diagnostic: %v", err)
	}
	for _, private := range []string{dsn, "test-private-user", "test-private-password", "private-db"} {
		if strings.Contains(err.Error(), private) {
			t.Fatal("connection diagnostic exposed private configuration")
		}
	}
}

func TestStartupDatabaseDiagnosticsExcludeDriverMessages(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&pq.Error{Code: "28P01", Message: "test-private-password", Detail: "test-private-user"}, "authentication failed (SQLSTATE=28P01)"},
		{&pq.Error{Code: "3D000", Message: "test-private-password"}, "database does not exist (SQLSTATE=3D000)"},
		{&pq.Error{Code: "test-private-password", Message: "test-private-user"}, "PostgreSQL rejected connection"},
		{context.DeadlineExceeded, "timed out"},
		{&net.DNSError{Name: "private-host", Err: "test-private-password"}, "DNS lookup failed"},
		{errors.New("test-private-password test-private-user"), "invalid database configuration"},
	} {
		got := safeStartupDatabaseError(tc.err)
		if !strings.Contains(got, tc.want) || strings.Contains(got, "private-") {
			t.Errorf("unsafe or unhelpful diagnostic: %q; want %q", got, tc.want)
		}
	}
}

func TestMediaStartupProcess(t *testing.T) {
	if os.Getenv("MEDIA_STARTUP_TEST_PROCESS") == "" {
		return
	}
	flag.CommandLine = flag.NewFlagSet("media", flag.ExitOnError)
	os.Args = []string{"media"}
	if os.Getenv("MEDIA_STARTUP_TEST_PROCESS") == "check" {
		os.Args = append(os.Args, "--check")
	}
	main()
}

func TestMediaDirectStartupFailureLogsOwnMaskedConfiguration(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	dsn := "postgres://test-private-log-user:test-private-log-password@" + address + "/butler?sslmode=disable"
	for _, scenario := range []string{"normal", "check", "validation", "grpc-listener", "http-listener", "http-query-listener"} {
		t.Run(scenario, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestMediaStartupProcess$")
			for _, entry := range os.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				if !strings.HasPrefix(key, "MEDIA_") && key != "BFF_SESSION_SECRET" && key != "ANALYZER_SERVICE_TOKEN" {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			secret := "test-private-log-signing-secret-0123456789"
			if scenario == "validation" {
				secret = "test-private-short"
			}
			driver := "postgres"
			if strings.HasSuffix(scenario, "-listener") {
				driver = "sqlite"
				cmd.Env = append(cmd.Env, "MEDIA_GRPC_ADDR=127.0.0.1:0")
				key := "MEDIA_HTTP_ADDR"
				if scenario == "grpc-listener" {
					key = "MEDIA_GRPC_ADDR"
				}
				address := "http://test-private-log-user:test-private-log-password@localhost/private-path"
				if scenario == "http-query-listener" {
					address = "127.0.0.1:8091?token=test-private-log-password"
				}
				cmd.Env = append(cmd.Env, key+"="+address)
			}
			cmd.Env = append(cmd.Env, "MEDIA_STARTUP_TEST_PROCESS="+scenario, "MEDIA_DB_DRIVER="+driver, "MEDIA_DATABASE_URL="+dsn,
				"MEDIA_SIGN_SECRET="+secret, "MEDIA_LIVE_TOKEN_SECRET=test-private-log-live-secret-0123456789")
			cmd.Dir = t.TempDir()
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatal("invalid startup configuration unexpectedly succeeded")
			}
			for _, expected := range []string{"[media] startup pid=", "runtime=", "cwd=", `MEDIA_DATABASE_URL="postgres://***:***@`, "source=environment", "FAILED"} {
				if !strings.Contains(string(output), expected) {
					t.Errorf("direct startup output is missing %q", expected)
				}
			}
			if (scenario == "normal" || scenario == "check") && !strings.Contains(string(output), "connection refused") {
				t.Error("database startup failure lost its connection-refused diagnostic")
			}
			if strings.HasSuffix(scenario, "-listener") {
				if !strings.Contains(string(output), "listener check FAILED") || !strings.Contains(string(output), "invalid listen") {
					t.Error("invalid listener failure lost its safe diagnostic")
				}
				if _, err := os.Stat(filepath.Join(cmd.Dir, "data")); !os.IsNotExist(err) {
					t.Fatal("failed listener startup initialized database or media directories")
				}
			}
			for _, private := range []string{secret, "test-private-log-user", "test-private-log-password", "test-private-log-live-secret-0123456789"} {
				if strings.Contains(string(output), private) {
					t.Errorf("direct startup exposed private configuration %q", private)
				}
			}
		})
	}
}

func TestListenerAndStorageErrorsDoNotEchoPrivateTargets(t *testing.T) {
	for _, err := range []error{
		&net.OpError{Op: "listen", Net: "tcp", Err: syscall.EADDRINUSE},
		&net.AddrError{Err: "test-private-password", Addr: "http://test-private-user:test-private-password@localhost"},
		&net.DNSError{Name: "test-private-password", Err: "test-private-password"},
		errors.New("test-private-password"),
	} {
		for _, shown := range []string{safeListenerError(err), safeStorageStartupError(err), safeMediaInitializationError(err)} {
			if strings.Contains(shown, "private-") {
				t.Fatal("startup error summary exposed a private target")
			}
		}
	}
	if !strings.Contains(safeListenerError(syscall.EADDRINUSE), "address already in use") {
		t.Fatal("startup listener failure lost its actionable cause")
	}
}
