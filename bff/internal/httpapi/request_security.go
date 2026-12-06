package httpapi

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type loginAttempt struct {
	count int
	reset time.Time
}

type loginLimiter struct {
	mu      sync.Mutex
	clients map[string]loginAttempt
}

// Only the socket peer is used. Arbitrary forwarded headers cannot select a
// fresh bucket. Behind a reverse proxy the shared limit is deliberately strict.
func (h *Handler) allowLogin(w http.ResponseWriter, r *http.Request) bool {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	if peer == "" {
		peer = "unknown"
	}
	now := time.Now()
	h.logins.mu.Lock()
	defer h.logins.mu.Unlock()
	if h.logins.clients == nil {
		h.logins.clients = make(map[string]loginAttempt)
	}
	for key, attempt := range h.logins.clients {
		if !now.Before(attempt.reset) {
			delete(h.logins.clients, key)
		}
	}
	attempt := h.logins.clients[peer]
	if attempt.reset.IsZero() {
		attempt.reset = now.Add(5 * time.Minute)
	}
	if attempt.count >= 10 || (len(h.logins.clients) >= 4096 && attempt.count == 0) {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(time.Until(attempt.reset).Seconds())+1)))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many login attempts; try again later"})
		return false
	}
	attempt.count++
	h.logins.clients[peer] = attempt
	return true
}

func (h *Handler) loginSucceeded(r *http.Request) {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	h.logins.mu.Lock()
	delete(h.logins.clients, peer)
	h.logins.mu.Unlock()
}

func (h *Handler) requestSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
		}
		origin := r.Header.Get("Origin")
		scheme := "http"
		if r.TLS != nil || h.cfg.CookieSecure {
			scheme = "https"
		}
		validSource := func(raw string) bool {
			u, err := url.Parse(raw)
			return err == nil && u.Scheme == scheme && strings.EqualFold(u.Host, r.Host) && u.User == nil
		}
		if r.Method == http.MethodOptions {
			if origin != "" && !validSource(origin) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request denied"})
				return
			}
			w.Header().Set("Allow", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			denied := origin != "" && !validSource(origin)
			if origin == "" {
				if ref := r.Header.Get("Referer"); ref != "" {
					denied = !validSource(ref)
				} else if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" {
					denied = true
				}
			}
			if denied {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request denied"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
