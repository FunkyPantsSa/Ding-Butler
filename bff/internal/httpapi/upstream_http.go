package httpapi

import (
	"net/http"
	"net/url"
	"strings"
	"time"
)

func validHTTPURL(target *url.URL) bool {
	return target != nil && target.Hostname() != "" && target.User == nil && (target.Scheme == "http" || target.Scheme == "https")
}

// serviceHTTPURL appends a service route to the configured path prefix and
// replaces any configured query with the values explicitly chosen by the caller.
func serviceHTTPURL(base, fallback, resource, query string) *url.URL {
	base = strings.TrimRight(base, "/")
	if base == "" {
		base = fallback
	}
	target, err := url.Parse(base)
	if err != nil || !validHTTPURL(target) {
		return nil
	}
	target.Path = strings.TrimRight(target.Path, "/") + resource
	target.RawPath, target.RawQuery, target.Fragment = "", query, ""
	return target
}

func (h *Handler) internalMediaURL(resource, query string) *url.URL {
	return serviceHTTPURL(h.cfg.MediaInternalBase, "http://127.0.0.1:8091", resource, query)
}

func (h *Handler) internalAnalyzerURL(resource string) *url.URL {
	return serviceHTTPURL(h.cfg.AnalyzerHTTP, "http://127.0.0.1:8092", resource, "")
}

func noServiceRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func serviceHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: noServiceRedirect}
}
