package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const SessionCookieName = "mb_session"

type Manager struct {
	mu                 sync.RWMutex
	secret             []byte
	liveSecret         []byte
	adminUser          string
	adminPass          string
	passwordHash       string
	credentialVersion  int64
	mustChangePassword bool
	authOptional       bool
	sessions           map[string]Session
	sessionStore       SessionStore
	sessionTTL         time.Duration
	secureCookies      bool
}

func New(sessionSecret, liveSecret, adminUser, adminPass string, authOptional bool) *Manager {
	return &Manager{
		sessions:     make(map[string]Session),
		sessionTTL:   DefaultSessionTimeoutMinutes * time.Minute,
		secret:       []byte(sessionSecret),
		liveSecret:   []byte(liveSecret),
		adminUser:    adminUser,
		adminPass:    adminPass,
		authOptional: authOptional,
	}
}

func (m *Manager) CheckCredentials(user, pass string) bool {
	_, ok := m.CheckCredentialsVersion(user, pass)
	return ok
}

// Return the version of the exact hash that was checked, even if a concurrent
// password change updates the manager while bcrypt is running.
func (m *Manager) CheckCredentialsVersion(user, pass string) (int64, bool) {
	m.mu.RLock()
	adminUser, passwordHash, adminPass := m.adminUser, m.passwordHash, m.adminPass
	version := m.credentialVersion
	m.mu.RUnlock()
	if user != adminUser {
		return version, false
	}
	if passwordHash != "" {
		return version, VerifyPassword(passwordHash, pass)
	}
	return version, pass == adminPass
}

func HashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

func VerifyPassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func (m *Manager) SetDatabaseCredential(username, hash string, version int64, mustChange bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// A request that read the old row before a password change may finish last.
	if version < m.credentialVersion {
		return
	}
	m.adminUser = username
	m.passwordHash = hash
	m.credentialVersion = version
	m.mustChangePassword = mustChange
	// Drop any in-memory fallback once the database credential is configured.
	m.adminPass = ""
}

func (m *Manager) MustChangePassword() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.mustChangePassword
}

func (m *Manager) IssueLiveToken(streamID string, ttlSec int64) (string, int64) {
	if ttlSec <= 0 {
		ttlSec = 60
	}
	exp := time.Now().Add(time.Duration(ttlSec) * time.Second).UnixMilli()
	sig := sign(m.liveSecret, fmt.Sprintf("live:%s:%d", streamID, exp))
	return fmt.Sprintf("%d.%s", exp, sig), exp
}

func sign(secret []byte, msg string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}
