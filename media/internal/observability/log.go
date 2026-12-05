// Package observability provides small, credential-safe fields for service logs.
package observability

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

// RequestID accepts only a bounded printable identifier, never arbitrary headers.
func RequestID(value string) string {
	if len(value) > 0 && len(value) <= 128 {
		valid := true
		for _, c := range value {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				valid = false
				break
			}
		}
		if valid {
			return value
		}
	}
	return uuid.NewString()
}

// ErrorKind deliberately does not include Error(): HTTP/SDK/process errors may
// contain camera credentials, signed query strings or private configuration.
func ErrorKind(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	case errors.Is(err, sql.ErrConnDone), errors.Is(err, sql.ErrTxDone):
		return "database_closed"
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Sprintf("process_exit_%d", exit.ExitCode())
	}
	var response minio.ErrorResponse
	if errors.As(err, &response) && response.StatusCode >= 100 && response.StatusCode <= 599 {
		return fmt.Sprintf("storage_http_%d", response.StatusCode)
	}
	var network net.Error
	if errors.As(err, &network) {
		if network.Timeout() {
			return "timeout"
		}
		return "network"
	}
	return "operation_failed"
}
