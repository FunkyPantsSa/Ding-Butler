package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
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
}

func New(sessionSecret, liveSecret, adminUser, adminPass string, authOptional bool) *Manager {
	return &Manager{
		secret:       []byte(sessionSecret),
		liveSecret:   []byte(liveSecret),
		adminUser:    adminUser,
		adminPass:    adminPass,
		authOptional: authOptional,
	}
}

func (m *Manager) CheckCredentials(user, pass string) bool {
	m.mu.RLock()
	adminUser, passwordHash, adminPass := m.adminUser, m.passwordHash, m.adminPass
	m.mu.RUnlock()
	if user != adminUser {
		return false
	}
	if passwordHash != "" {
		return VerifyPassword(passwordHash, pass)
	}
	return pass == adminPass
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

func (m *Manager) IssueSessionCookie(w http.ResponseWriter, username string) {
	exp := time.Now().Add(24 * time.Hour).Unix()
	m.mu.RLock()
	version := m.credentialVersion
	m.mu.RUnlock()
	payload := fmt.Sprintf("%s:%d:%d", username, exp, version)
	sig := sign(m.secret, payload)
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    fmt.Sprintf("%s.%d.%d.%s", username, exp, version, sig),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Expires:  time.Unix(exp, 0),
	})
}

func (m *Manager) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
	})
}

func (m *Manager) VerifyRequest(r *http.Request) (string, bool) {
	m.mu.RLock()
	authOptional, adminUser, credentialVersion := m.authOptional, m.adminUser, m.credentialVersion
	m.mu.RUnlock()
	if authOptional {
		return adminUser, true
	}
	c, err := r.Cookie(SessionCookieName)
	if err != nil {
		return "", false
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) < 3 {
		return "", false
	}
	// Usernames may contain dots; the final fields are expiry, credential
	// version and signature. Continue to accept legacy cookies only for
	// managers that are not using a database credential version.
	var username, expPart, versionPart, signature string
	if len(parts) >= 4 {
		username = strings.Join(parts[:len(parts)-3], ".")
		expPart, versionPart, signature = parts[len(parts)-3], parts[len(parts)-2], parts[len(parts)-1]
	} else {
		if credentialVersion != 0 {
			return "", false
		}
		username = strings.Join(parts[:len(parts)-2], ".")
		expPart, signature = parts[len(parts)-2], parts[len(parts)-1]
		versionPart = "0"
	}
	exp, err := strconv.ParseInt(expPart, 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return "", false
	}
	version, err := strconv.ParseInt(versionPart, 10, 64)
	if err != nil || version != credentialVersion {
		return "", false
	}
	expected := sign(m.secret, fmt.Sprintf("%s:%d:%d", username, exp, version))
	if !hmac.Equal([]byte(signature), []byte(expected)) {
		return "", false
	}
	return username, true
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
