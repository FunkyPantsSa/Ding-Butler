package httpserver

import (
	"bufio"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/observability"
)

type loggedResponse struct {
	http.ResponseWriter
	status int
}

func (w *loggedResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *loggedResponse) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	if status >= 200 || status == http.StatusSwitchingProtocols {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *loggedResponse) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func (w *loggedResponse) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *loggedResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func withRequestLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		id := observability.RequestID(r.Header.Get("X-Request-ID"))
		w.Header().Set("X-Request-ID", id)
		r.Header.Set("X-Request-ID", id)
		rw := &loggedResponse{ResponseWriter: w}
		// Proxy handlers rewrite URLs, so capture only approved fields beforehand.
		path := r.URL.Path
		streamID := r.URL.Query().Get("stream_id")
		if streamID == "" && path == "/webrtc" {
			streamID = r.URL.Query().Get("src")
		}
		if len(streamID) > 128 || !mediapath.ValidStreamID(streamID) {
			streamID = ""
		}
		next.ServeHTTP(rw, r)
		status := rw.status
		if status == 0 {
			status = http.StatusOK
		}
		if status < 400 && quietHTTPRoute(path, r.Method) {
			return
		}
		route := r.Pattern
		if route == "" {
			route = "unmatched"
			// Authentication can reject before the mux selects a route.
			for _, known := range []string{"/discover", "/mi/creds", "/mi/devices", "/mi/login/start", "/mi/login/send-code", "/mi/login/verify", "/storage", "/storage/objects", "/storage/cleanup/preview", "/storage/cleanup", "/recordings/cleanup/preview", "/recordings/cleanup", "/recordings/cleanup/jobs", "/recordings/storage", "/recordings/storage/cache", "/recordings/archive", "/recordings/exports", "/streams/diagnostics", "/streams/preset-probe", "/streams/xiaomi-presets", "/streams/probes"} {
				if path == known {
					route = known
					break
				}
			}
			if strings.HasPrefix(path, "/recordings/cleanup/jobs/") {
				route = "/recordings/cleanup/jobs/"
			}
			if strings.HasPrefix(path, "/streams/probes/") {
				route = "/streams/probes/"
			}
		}
		level := "INFO"
		if status >= 400 {
			level = "WARN"
		}
		log.Printf("[media][http] level=%s request_id=%q method=%q route=%q stream_id=%q status=%d elapsed_ms=%d", level, id, r.Method, route, streamID, status, time.Since(started).Milliseconds())
	})
}

func quietHTTPRoute(path, method string) bool {
	return path == "/healthz" || path == "/metrics" || strings.HasPrefix(path, "/live/") || strings.HasPrefix(path, "/files/") || path == "/webrtc" || method == http.MethodGet && (path == "/streams/probes" || strings.HasPrefix(path, "/streams/probes/") || path == "/recordings/cleanup/jobs" || strings.HasPrefix(path, "/recordings/cleanup/jobs/") || path == "/storage/retention/policy" || path == "/storage/retention/jobs" || strings.HasPrefix(path, "/storage/retention/jobs/"))
}
