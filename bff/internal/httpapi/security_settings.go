package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
)

type securitySettings struct {
	SessionTimeoutMinutes int `json:"session_timeout_minutes"`
}

func (h *Handler) loadSecuritySettings(r *http.Request) (securitySettings, error) {
	settings := securitySettings{auth.DefaultSessionTimeoutMinutes}
	if h.st == nil {
		return settings, nil
	}
	raw, err := h.st.GetSetting(r.Context(), "security")
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		return settings, err
	}
	if err := h.auth.SetSessionTimeout(settings.SessionTimeoutMinutes); err != nil {
		return settings, err
	}
	return settings, nil
}

func (h *Handler) refreshAuthentication(r *http.Request) error {
	if !h.cfg.AuthOptional && h.st != nil {
		credential, err := h.st.AdminCredential(r.Context())
		if err == nil {
			h.auth.SetDatabaseCredential(credential.Username, credential.PasswordHash, credential.Version, credential.MustChangePassword)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	settings, err := h.loadSecuritySettings(r)
	if err != nil {
		return err
	}
	return h.auth.SetSessionTimeout(settings.SessionTimeoutMinutes)
}

func (h *Handler) handleGetSecuritySettings(w http.ResponseWriter, r *http.Request) {
	settings, err := h.loadSecuritySettings(r)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "security settings unavailable"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, settings)
}

func (h *Handler) handlePutSecuritySettings(w http.ResponseWriter, r *http.Request) {
	current, ok := h.auth.RequestSession(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var settings securitySettings
	decoder := json.NewDecoder(io.LimitReader(r.Body, 4097))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&settings); err != nil || decoder.Decode(new(any)) != io.EOF || settings.SessionTimeoutMinutes < 1 || settings.SessionTimeoutMinutes > auth.MaxSessionTimeoutMinutes {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session_timeout_minutes must be an integer from 1 to 1440"})
		return
	}
	if h.st == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "security settings unavailable"})
		return
	}
	var session auth.Session
	var err error
	if h.cfg.AuthOptional {
		err = h.st.PutSecuritySettings(r.Context(), settings.SessionTimeoutMinutes)
	} else {
		session, err = h.auth.RenewSessionForCredential(w, r, current.Username, current.CredentialVersion, &settings.SessionTimeoutMinutes)
	}
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, auth.ErrSessionRevoked) || errors.Is(err, auth.ErrCredentialChanged) {
			status = http.StatusUnauthorized
		}
		writeJSON(w, status, map[string]string{"error": "could not save settings or renew session; sign in again if expired"})
		return
	}
	_ = h.auth.SetSessionTimeout(settings.SessionTimeoutMinutes)
	writeJSON(w, http.StatusOK, map[string]any{"session_timeout_minutes": settings.SessionTimeoutMinutes, "expires_at": session.ExpiresAt})
}
