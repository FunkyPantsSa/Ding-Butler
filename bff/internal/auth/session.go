package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const DefaultSessionTimeoutMinutes = 30
const MaxSessionTimeoutMinutes = 24 * 60

var ErrCredentialChanged = errors.New("administrator credential changed")
var ErrSessionRevoked = errors.New("session was revoked or expired")

type Session struct {
	Username          string
	CredentialVersion int64
	CreatedAt         int64
	ExpiresAt         int64
}

type SessionStore interface {
	SaveAuthSession(context.Context, string, Session) error
	FindAuthSession(context.Context, string) (Session, error)
	DeleteAuthSession(context.Context, string) error
	RotateAuthSession(context.Context, string, string, Session, *int) (Session, error)
}

func (m *Manager) SetSessionStore(s SessionStore) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessionStore = s
}

func (m *Manager) ConfigureCookieSecurity(secure bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.secureCookies = secure
}

func (m *Manager) SetSessionTimeout(minutes int) error {
	if minutes < 1 || minutes > MaxSessionTimeoutMinutes {
		return fmt.Errorf("session timeout must be 1 to %d minutes", MaxSessionTimeoutMinutes)
	}
	m.mu.Lock()
	m.sessionTTL = time.Duration(minutes) * time.Minute
	m.mu.Unlock()
	return nil
}

func (m *Manager) SessionTimeoutMinutes() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return int(m.sessionTTL / time.Minute)
}

// IssueSessionCookie remains available for package clients without a request.
// HTTP handlers use IssueSession so database failures never become successful logins.
func (m *Manager) IssueSessionCookie(w http.ResponseWriter, username string) {
	_, _ = m.IssueSession(w, nil, username)
}

func (m *Manager) IssueSession(w http.ResponseWriter, r *http.Request, username string) (Session, error) {
	m.mu.RLock()
	version := m.credentialVersion
	m.mu.RUnlock()
	return m.IssueSessionForCredential(w, r, username, version)
}

func (m *Manager) IssueSessionForCredential(w http.ResponseWriter, r *http.Request, username string, version int64) (Session, error) {
	return m.issueSession(w, r, username, version, false, nil)
}

func (m *Manager) RenewSessionForCredential(w http.ResponseWriter, r *http.Request, username string, version int64, minutes *int) (Session, error) {
	return m.issueSession(w, r, username, version, true, minutes)
}

func (m *Manager) issueSession(w http.ResponseWriter, r *http.Request, username string, version int64, renew bool, minutes *int) (Session, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Session{}, err
	}
	token := hex.EncodeToString(raw[:])
	key := sessionHash(token)
	now := time.Now()
	m.mu.RLock()
	session := Session{username, version, now.UnixMilli(), now.Add(m.sessionTTL).UnixMilli()}
	store, secure := m.sessionStore, m.secureCookies
	m.mu.RUnlock()
	if store != nil {
		// The database selects the current policy under its issuance lock; an
		// in-flight request must not issue against an old manager TTL snapshot.
		session.ExpiresAt = now.Add(24 * time.Hour).UnixMilli()
	}
	if minutes != nil {
		if *minutes < 1 || *minutes > MaxSessionTimeoutMinutes {
			return Session{}, fmt.Errorf("invalid session timeout")
		}
		session.ExpiresAt = now.Add(time.Duration(*minutes) * time.Minute).UnixMilli()
	}
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
		secure = secure || r.TLS != nil
	}
	if store != nil {
		var err error
		if renew {
			if r == nil {
				return Session{}, ErrSessionRevoked
			}
			session, err = store.RotateAuthSession(ctx, m.requestSessionKey(r), key, session, minutes)
		} else {
			err = store.SaveAuthSession(ctx, key, session)
			if err == nil {
				session, err = store.FindAuthSession(ctx, key)
			}
		}
		if err != nil {
			return Session{}, err
		}
	} else {
		m.mu.Lock()
		if version != m.credentialVersion {
			m.mu.Unlock()
			return Session{}, ErrCredentialChanged
		}
		if renew {
			if r == nil {
				m.mu.Unlock()
				return Session{}, ErrSessionRevoked
			}
			oldKey := m.requestSessionKey(r)
			old, ok := m.sessions[oldKey]
			if !ok || old.Username != username || old.ExpiresAt <= now.UnixMilli() {
				m.mu.Unlock()
				return Session{}, ErrSessionRevoked
			}
			delete(m.sessions, oldKey)
		}
		for id, old := range m.sessions {
			if old.ExpiresAt <= now.UnixMilli() {
				delete(m.sessions, id)
			}
		}
		m.sessions[key] = session
		m.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookieName, Value: "v2." + token + "." + sign(m.secret, "session:"+token),
		Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
		Expires: time.UnixMilli(session.ExpiresAt), MaxAge: int(time.Until(time.UnixMilli(session.ExpiresAt)).Seconds()) + 1,
	})
	return session, nil
}

func sessionHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (m *Manager) requestSessionKey(r *http.Request) string {
	c, err := r.Cookie(SessionCookieName)
	if err != nil {
		return ""
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 3 || parts[0] != "v2" || len(parts[1]) != 64 || len(parts[2]) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(parts[1]); err != nil || !hmac.Equal([]byte(parts[2]), []byte(sign(m.secret, "session:"+parts[1]))) {
		return ""
	}
	return sessionHash(parts[1])
}

func (m *Manager) RequestSession(r *http.Request) (Session, bool) {
	m.mu.RLock()
	optional, user, version, ttl, store := m.authOptional, m.adminUser, m.credentialVersion, m.sessionTTL, m.sessionStore
	m.mu.RUnlock()
	if optional {
		return Session{Username: user}, true
	}
	key := m.requestSessionKey(r)
	if key == "" {
		return Session{}, false
	}
	var session Session
	if store != nil {
		var err error
		session, err = store.FindAuthSession(r.Context(), key)
		if err != nil {
			return Session{}, false
		}
	} else {
		m.mu.RLock()
		session = m.sessions[key]
		m.mu.RUnlock()
	}
	// A shorter policy applies to sessions already issued. A longer policy does
	// not extend an existing credential beyond the expiry it was issued with.
	if store == nil {
		if limit := session.CreatedAt + ttl.Milliseconds(); limit < session.ExpiresAt {
			session.ExpiresAt = limit
		}
	}
	if session.Username == "" || session.CredentialVersion != version || time.Now().UnixMilli() >= session.ExpiresAt {
		return Session{}, false
	}
	return session, true
}

func (m *Manager) VerifyRequest(r *http.Request) (string, bool) {
	session, ok := m.RequestSession(r)
	return session.Username, ok
}

func (m *Manager) RevokeSession(r *http.Request) error {
	key := m.requestSessionKey(r)
	if key == "" {
		return nil
	}
	m.mu.RLock()
	store := m.sessionStore
	m.mu.RUnlock()
	if store != nil {
		return store.DeleteAuthSession(r.Context(), key)
	}
	m.mu.Lock()
	delete(m.sessions, key)
	m.mu.Unlock()
	return nil
}

func (m *Manager) ClearSessionCookie(w http.ResponseWriter) {
	m.ClearSessionCookieForRequest(w, nil)
}

func (m *Manager) ClearSessionCookieForRequest(w http.ResponseWriter, r *http.Request) {
	m.mu.RLock()
	secure := m.secureCookies
	m.mu.RUnlock()
	if r != nil {
		secure = secure || r.TLS != nil
	}
	http.SetCookie(w, &http.Cookie{Name: SessionCookieName, Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
}
