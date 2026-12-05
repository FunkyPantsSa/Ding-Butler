package main

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/lib/pq"
	"modernc.org/sqlite"
)

func startupDatabaseDriver(driver string) string {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "postgres", "postgresql", "pgsql":
		return "postgres"
	default:
		return "sqlite"
	}
}

// checkStartupDatabase never initializes schemas, imports credentials, or starts
// media workers. PostgreSQL uses the same driver as normal startup, so this checks
// authentication and TLS as well as network reachability.
func checkStartupDatabase(parent context.Context, cfg config.Config) error {
	started := time.Now()
	driver := startupDatabaseDriver(cfg.DBDriver)
	dsn := cfg.DatabaseURL
	if driver == "sqlite" {
		if cfg.DBPath == ":memory:" {
			log.Printf("[media] database check deferred: driver=sqlite in-memory database initializes at service startup")
			return nil
		}
		_, err := os.Stat(cfg.DBPath)
		if os.IsNotExist(err) {
			log.Printf("[media] database check deferred: driver=sqlite database does not exist; service startup will initialize it")
			return nil
		}
		if err != nil {
			return fmt.Errorf("database check driver=sqlite: %s", safeStartupDatabaseError(err))
		}
		absolute, err := filepath.Abs(cfg.DBPath)
		if err != nil {
			return fmt.Errorf("database check driver=sqlite: cannot resolve database path")
		}
		uriPath := filepath.ToSlash(absolute)
		if !strings.HasPrefix(uriPath, "/") {
			uriPath = "/" + uriPath // Windows drive paths use file:///C:/...
		}
		uri := url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro"}
		dsn = uri.String()
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return fmt.Errorf("database check driver=%s: %s", driver, safeStartupDatabaseError(err))
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("database check driver=%s elapsed=%s: %s", driver, time.Since(started).Round(time.Millisecond), safeStartupDatabaseError(err))
	}
	if driver == "sqlite" {
		var version int
		if err := db.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&version); err != nil {
			return fmt.Errorf("database check driver=sqlite: %s", safeStartupDatabaseError(err))
		}
	}
	log.Printf("[media] database check OK: driver=%s elapsed=%s (read-only, no migrations)", driver, time.Since(started).Round(time.Millisecond))
	return nil
}

// Driver error messages can contain a complete DSN, password, or user name.
// Emit only known diagnostic categories and validated SQLSTATE codes.
func safeStartupDatabaseError(err error) string {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() & 0xff {
		case 5, 6:
			return "SQLite database is busy or locked; check other database writers"
		case 11, 26:
			return "SQLite database is corrupt or is not a SQLite database"
		case 8, 14:
			return "SQLite database cannot be opened read-only; check file path and permissions"
		default:
			return fmt.Sprintf("SQLite database check failed (code=%d)", sqliteErr.Code())
		}
	}
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		code := string(pgErr.Code)
		if len(code) == 5 && strings.IndexFunc(code, func(r rune) bool {
			return !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z')
		}) == -1 {
			switch pgErr.Code.Class() {
			case "28":
				return "PostgreSQL authentication failed (SQLSTATE=" + code + "); check user/password and pg_hba.conf"
			case "3D":
				return "PostgreSQL database does not exist (SQLSTATE=" + code + ")"
			case "08":
				return "PostgreSQL connection failed (SQLSTATE=" + code + ")"
			default:
				return "PostgreSQL rejected connection (SQLSTATE=" + code + ")"
			}
		}
		return "PostgreSQL rejected connection; check server logs"
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() {
		return "database connection timed out; check host/port, routing and firewall"
	}
	if errors.Is(err, context.Canceled) {
		return "database check canceled"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "database host DNS lookup failed"
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return "database connection refused; check host/port and server listener"
	}
	var unknownCA x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalidCertificate x509.CertificateInvalidError
	if errors.As(err, &unknownCA) || errors.As(err, &hostname) || errors.As(err, &invalidCertificate) {
		return "database TLS certificate validation failed; check sslmode and certificate configuration"
	}
	if errors.Is(err, os.ErrPermission) {
		return "database file permission denied"
	}
	if errors.As(err, &netErr) {
		return "database network connection failed; check host/port and routing"
	}
	return "invalid database configuration or database unavailable; check DSN, TLS settings and server logs"
}

func safeMediaInitializationError(err error) string {
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "cannot decrypt xiaomi credentials"):
		return "cannot decrypt stored Xiaomi credentials; restore the original MEDIA_MI_CREDS_KEY"
	case strings.Contains(message, "encrypted xiaomi credentials"), strings.Contains(message, "xiaomi credential encryption version"), strings.Contains(message, "xiaomi credential payload"):
		return "stored Xiaomi credentials are invalid; check database contents and encryption key"
	case strings.Contains(message, "legacy xiaomi credential"):
		return "legacy Xiaomi credential import failed; check MEDIA_MI_CREDS_PATH and file permissions"
	case strings.Contains(message, "initialize xiaomi credential database table"):
		return "Xiaomi credential schema initialization failed; check database schema and CREATE/ALTER permissions"
	default:
		return safeStartupDatabaseError(err)
	}
}

func safeListenerError(err error) string {
	var addressErr *net.AddrError
	var dnsErr *net.DNSError
	var networkErr net.Error
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		return "address already in use; stop the existing listener or select another port"
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return "listen address is not available on this host"
	case errors.Is(err, os.ErrPermission):
		return "listener permission denied"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.As(err, &addressErr):
		return "invalid listen address; expected host:port"
	case errors.As(err, &dnsErr):
		if dnsErr.Err == "unknown port" {
			return "invalid listen port; expected a numeric TCP port"
		}
		return "listener host DNS lookup failed"
	case errors.As(err, &networkErr) && networkErr.Timeout():
		return "network operation timed out"
	case errors.Is(err, net.ErrClosed):
		return "listener closed"
	default:
		return "listener or network operation failed; check the masked address configuration"
	}
}

func safeStorageStartupError(err error) string {
	var networkErr net.Error
	if errors.As(err, &networkErr) {
		return safeListenerError(err)
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "accessdenied"), strings.Contains(message, "access denied"), strings.Contains(message, "access key"), strings.Contains(message, "signature"):
		return "object storage authentication or authorization failed; check MEDIA_S3_ACCESS_KEY and MEDIA_S3_SECRET_KEY"
	case strings.Contains(message, "certificate"), strings.Contains(message, "tls"), strings.Contains(message, "ssl"):
		return "object storage TLS or certificate validation failed"
	case strings.Contains(message, "endpoint"), strings.Contains(message, "url"):
		return "invalid object storage endpoint; check MEDIA_S3_ENDPOINT"
	default:
		return "object storage initialization failed; check masked MEDIA_S3_* configuration, bucket permissions and server logs"
	}
}
