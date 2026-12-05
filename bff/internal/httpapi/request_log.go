package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Generate an ID at the public boundary instead of trusting a browser-supplied
// value. The same ID follows internal HTTP/gRPC calls and is returned to the UI.
func requestDiagnostics(logger *log.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var random [16]byte
			id := ""
			if _, err := rand.Read(random[:]); err == nil {
				id = hex.EncodeToString(random[:])
			} else {
				id = fmt.Sprintf("bff-%x-%x", time.Now().UnixNano(), middleware.NextRequestID())
			}
			r = r.WithContext(context.WithValue(r.Context(), middleware.RequestIDKey, id))
			w.Header().Set("X-Request-ID", id)
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			started := time.Now()
			defer func() {
				status := ww.Status()
				if status == 0 {
					status = http.StatusOK
				}
				route := "<unmatched>"
				if rc := chi.RouteContext(r.Context()); rc != nil && rc.RoutePattern() != "" {
					route = rc.RoutePattern()
				}
				elapsed := time.Since(started)
				if !shouldLogRequest(r.Method, route, status, elapsed) {
					return
				}
				level := "INFO"
				if status >= 500 {
					level = "ERROR"
				} else if status >= 400 {
					level = "WARN"
				}
				// Route templates exclude query strings, media refs and unknown paths.
				logger.Printf("[bff.http] level=%s request_id=%q method=%q route=%q resource_id=%q status=%d elapsed_ms=%d bytes=%d", level, id, r.Method, route, logResourceID(chi.URLParam(r, "id")), status, elapsed.Milliseconds(), ww.BytesWritten())
			}()
			next.ServeHTTP(ww, r)
		})
	}
}

func shouldLogRequest(method, route string, status int, elapsed time.Duration) bool {
	if status >= 400 {
		return true
	}
	if method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions {
		return true
	}
	// A long-lived event subscription is expected to outlive the slow threshold.
	return elapsed >= 2*time.Second && route != "/api/events/stream"
}

func logResourceID(value string) string {
	if len(value) > 128 {
		return "<redacted>"
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return "<redacted>"
		}
	}
	return value
}

// Keep the callers' timeouts and redirect policy while adding correlation and
// safe transport diagnostics. Never log a request URL, body or error string:
// net/http errors can include credentials and signed query parameters.
func doServiceRequest(client *http.Client, req *http.Request, service string) (*http.Response, error) {
	req = req.Clone(req.Context())
	if id := middleware.GetReqID(req.Context()); id != "" {
		req.Header.Set("X-Request-ID", id)
	}
	started := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(started)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	if err != nil || shouldLogRequest(req.Method, "", status, elapsed) {
		level := "INFO"
		if err != nil || status >= 500 {
			level = "ERROR"
		} else if status >= 400 {
			level = "WARN"
		}
		log.Printf("[bff.upstream] level=%s request_id=%q service=%s method=%q status=%d elapsed_ms=%d reason=%s", level, middleware.GetReqID(req.Context()), service, req.Method, status, elapsed.Milliseconds(), transportErrorReason(err))
	}
	return resp, err
}

func transportErrorReason(err error) string {
	if err == nil {
		return "none"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "network"
	}
	return "transport"
}
