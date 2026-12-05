package store

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"

	"github.com/lib/pq"
)

// ConnectionFailureReason returns diagnostic categories, never the original
// error text: SQL and Redis errors can contain credentials or connection URLs.
func ConnectionFailureReason(err error) string {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		// Only recognized SQLSTATE names are emitted. Server error messages,
		// details, hints and identifiers can all contain private information.
		if name := pgErr.Code.Name(); name != "" {
			return fmt.Sprintf("SQLSTATE=%s %s", pgErr.Code, name)
		}
		return "PostgreSQL server rejected connection"
	}
	var dnsErr *net.DNSError
	var addrErr *net.AddrError
	var netErr net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "connection timeout"
	case errors.Is(err, context.Canceled):
		return "connection check canceled"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused (server/port is not accepting connections)"
	case errors.Is(err, syscall.EADDRINUSE):
		return "address already in use (another process is listening on this endpoint)"
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return "listen address is not available on this host"
	case errors.Is(err, syscall.EACCES):
		return "permission denied"
	case errors.As(err, &dnsErr):
		return "DNS lookup failed"
	case errors.As(err, &addrErr):
		return "invalid network address (expected host:port)"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "connection timeout"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "network/host unreachable"
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "noauth"), strings.Contains(message, "wrongpass"):
		return "Redis authentication failed; check password and ACL permissions"
	case strings.Contains(message, "certificate"), strings.Contains(message, "tls"), strings.Contains(message, "ssl"):
		return "TLS/SSL negotiation or certificate validation failed"
	case strings.Contains(message, "authentication"), strings.Contains(message, "password"):
		return "authentication failed"
	case strings.Contains(message, "invalid"), strings.Contains(message, "missing"):
		return "invalid connection configuration"
	default:
		return "connection failed; check server availability, database and permissions"
	}
}
