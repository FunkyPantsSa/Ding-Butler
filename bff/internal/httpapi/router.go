package httpapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	commonv1 "github.com/ding-butler/mi-butler/api/gen/go/common/v1"
	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/events"
	"github.com/ding-butler/mi-butler/bff/internal/notify"
	"github.com/ding-butler/mi-butler/bff/internal/patrol"
	"github.com/ding-butler/mi-butler/bff/internal/report"
	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/internal/stream"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/redis/go-redis/v9"
)

type Handler struct {
	cfg              config.Config
	st               *store.Store
	rdb              *redis.Client
	auth             *auth.Manager
	streamMgr        *stream.Manager
	consumer         *events.Consumer
	sse              *events.SSEHub
	reporter         *report.Generator
	mediaClient      mediav1.MediaServiceClient
	alertSnapshots   notify.AlertSnapshots
	analyzerClient   analyzerv1.AnalyzerServiceClient
	startedAt        time.Time
	ruleSimulation   simulationGate
	logins           loginLimiter
	databasePreviews databasePreviewRegistry
	startBackground  func(func(context.Context))
	startPatrol      bool
	notifySettingsMu sync.Mutex
	qqBindingMu      sync.Mutex
}

type RouterOption func(*Handler)

// WithBackgroundRunner lets the service wait for settings-triggered work before
// closing its database and internal clients during shutdown.
func WithBackgroundRunner(run func(func(context.Context))) RouterOption {
	return func(h *Handler) { h.startBackground = run }
}

func WithPatrolWorker() RouterOption {
	return func(h *Handler) { h.startPatrol = true }
}

func NewRouter(
	cfg config.Config,
	st *store.Store,
	rdb *redis.Client,
	authMgr *auth.Manager,
	streamMgr *stream.Manager,
	consumer *events.Consumer,
	sse *events.SSEHub,
	reporter *report.Generator,
	mediaClient mediav1.MediaServiceClient,
	analyzerClient analyzerv1.AnalyzerServiceClient,
	options ...RouterOption,
) http.Handler {
	h := &Handler{
		cfg:             cfg,
		st:              st,
		rdb:             rdb,
		auth:            authMgr,
		streamMgr:       streamMgr,
		consumer:        consumer,
		sse:             sse,
		reporter:        reporter,
		mediaClient:     mediaClient,
		alertSnapshots:  notify.NewAlertSnapshots(st, mediaClient, cfg.MediaInternalBase),
		analyzerClient:  analyzerClient,
		startedAt:       time.Now(),
		startBackground: func(work func(context.Context)) { go work(context.Background()) },
	}
	for _, option := range options {
		option(h)
	}

	if h.startPatrol {
		mediaBase := ""
		if target := h.internalMediaURL("", ""); target != nil {
			mediaBase = target.String()
		}
		service := &patrol.Service{Store: st, Calibration: streamMgr, IO: patrol.Transport{
			Presets: h.patrolPresets, MediaBase: mediaBase, MediaToken: cfg.MediaServiceTokenValue(),
			AnalyzerBase: cfg.AnalyzerHTTP, AnalyzerToken: cfg.AnalyzerServiceTokenValue(),
		}}
		for _, work := range []func(context.Context){service.Schedule, service.Capture, service.Compare, service.Review} {
			h.startBackground(work)
		}
	}

	if st != nil {
		authMgr.SetSessionStore(st)
	}
	authMgr.ConfigureCookieSecurity(cfg.CookieSecure)

	r := chi.NewRouter()
	r.Use(requestDiagnostics(log.Default()))
	r.Use(middleware.Recoverer)
	r.Use(h.requestSecurity)

	r.Get("/healthz", h.handleHealth)
	r.Get("/metrics", h.handleMetrics)

	r.Route("/api", func(api chi.Router) {
		api.Get("/health", h.handleHealth)
		api.Post("/auth/login", h.handleLogin)
		api.Post("/auth/logout", h.handleLogout)
		api.Get("/auth/me", h.handleAuthMe)

		api.Group(func(priv chi.Router) {
			priv.Use(h.requireAuth)
			priv.Put("/auth/password", h.handleChangePassword)
			priv.Get("/settings/security", h.handleGetSecuritySettings)
			priv.Put("/settings/security", h.handlePutSecuritySettings)
			priv.Get("/settings/media-access", h.handleGetMediaAccess)
			priv.Put("/settings/media-access", h.handlePutMediaAccess)

			priv.Get("/streams", h.handleListStreams)
			priv.Post("/streams", h.handleCreateStream)
			priv.Get("/streams/export", h.handleExportStreams)
			priv.Post("/streams/import", h.handleImportStreams)
			priv.Get("/streams/{id}", h.handleGetStream)
			priv.Put("/streams/{id}", h.handleUpdateStream)
			priv.Delete("/streams/{id}", h.handleDeleteStream)
			priv.Post("/streams/{id}/reconnect", h.handleReconnectStream)
			priv.Post("/streams/{id}/ptz", h.handlePTZ)
			priv.Post("/streams/{id}/mode", h.handleMode)
			priv.Post("/streams/{id}/analysis-settings", h.handleAnalysisSettings)
			priv.Get("/streams/{id}/presets", h.handleListPresets)
			priv.Get("/streams/{id}/xiaomi-presets", h.handleXiaomiPresets)
			priv.Get("/streams/{id}/patrol-plan", h.handlePatrolPlan)
			priv.Put("/streams/{id}/patrol-plan", h.handlePatrolPlan)
			priv.Get("/streams/{id}/patrol-runs", h.handlePatrolRuns)
			priv.Post("/streams/{id}/patrol-runs", h.handlePatrolRuns)
			priv.Get("/streams/{id}/patrol-runs/{run_id}", h.handlePatrolRun)
			priv.Post("/streams/{id}/patrol-runs/{run_id}/stop", h.handlePatrolRun)
			priv.Post("/streams/{id}/patrol-runs/{run_id}/points/{ordinal}/confirm", h.handlePatrolRun)
			priv.Post("/streams/{id}/xiaomi-presets", h.handleXiaomiPresets)
			priv.Put("/streams/{id}/presets", h.handleUpsertPreset)
			priv.Delete("/streams/{id}/presets/{preset_id}", h.handleDeletePreset)
			priv.Post("/streams/{id}/presets/{preset_id}/goto", h.handleGotoPreset)
			priv.Get("/streams/{id}/live-token", h.handleLiveToken)
			priv.Get("/streams/{id}/snapshot", h.handleLiveSnapshot)
			priv.Get("/streams/{id}/segments", h.handleSegments)
			priv.Get("/streams/{id}/calibration", h.handleGetCalibration)
			priv.Put("/streams/{id}/calibration", h.handlePutCalibration)
			priv.Post("/streams/{id}/analysis", h.handleSetAnalysis)
			priv.Get("/streams/{id}/detections", h.handleStreamDetections)
			priv.Get("/streams/{id}/live-detections", h.handleLiveDetections)
			priv.Get("/streams/{id}/calibrations", h.handleStreamCalibrations)
			priv.Post("/streams/{id}/calibrations/cleanup", h.handleCleanupCalibrationVersions)
			priv.Delete("/streams/{id}/calibrations/{version}", h.handleDeleteCalibrationVersion)
			priv.Post("/streams/{id}/calibrations/{version}/restore", h.handleRestoreCalibrationVersion)
			priv.Get("/calibrations", h.handleListCalibrations)

			priv.Get("/cameras/discover", h.handleDiscoverCameras)
			priv.Get("/mi/creds", h.handleProxyMiCreds)
			priv.Post("/mi/creds", h.handleProxyMiCreds)
			priv.Delete("/mi/creds", h.handleProxyMiCreds)
			priv.Get("/mi/devices", h.handleProxyMiDevices)
			priv.Post("/mi/login/start", h.handleProxyMiLoginStart)
			priv.Post("/mi/login/send-code", h.handleProxyMiSendCode)
			priv.Post("/mi/login/verify", h.handleProxyMiVerify)

			priv.Get("/events", h.handleListEvents)
			priv.Get("/events/stats", h.handleEventStats)
			priv.Get("/events/stream", h.handleSSE)
			priv.Get("/events/{id}", h.handleGetEvent)
			priv.Get("/events/{id}/snapshot", h.handleAlertSnapshot)
			priv.Post("/events/{id}", h.handleUpdateEvent)
			priv.Post("/events/clear", h.handleClearEvents)

			priv.Get("/outbox", h.handleListOutbox)
			priv.Post("/outbox/{id}/retry", h.handleRetryOutbox)

			priv.Get("/media/{ref}", h.handleMedia)
			priv.Get("/live/{format}", h.handleProxiedLive)
			priv.Get("/reports/daily", h.handleDailyReport)

			priv.Get("/settings/notifications", h.handleGetSettings)
			priv.Put("/settings/notifications", h.handlePutSettings)
			priv.Patch("/settings/notifications", h.handlePutSettings)
			priv.Post("/settings/notifications/qq/bind", h.handleBindQQTarget)
			priv.Post("/settings/notifications/qq/test-image", h.handleTestQQImage)
			priv.Get("/alert-capabilities", h.handleAlertCapabilities)
			priv.Get("/alert-rules", h.handleListAlertRules)
			priv.Post("/alert-rules", h.handleCreateAlertRule)
			priv.Post("/alert-rules/validate", h.handleValidateAlertRule)
			priv.Post("/alert-rules/simulate", h.handleSimulateAlertRule)
			priv.Post("/alert-rule-matches/{id}/retry", h.handleRetryRuleMatch)
			priv.Get("/alert-rules/{id}", h.handleGetAlertRule)
			priv.Put("/alert-rules/{id}", h.handleUpdateAlertRule)
			priv.Delete("/alert-rules/{id}", h.handleDeleteAlertRule)
			priv.Post("/alert-rules/{id}/simulate", h.handleSimulateAlertRule)
			priv.Get("/settings/zone-types", h.handleGetZoneTypes)
			priv.Put("/settings/zone-types", h.handlePutZoneTypes)
			priv.Get("/settings/alerts", h.handleGetAlertSettings)
			priv.Put("/settings/alerts", h.handlePutAlertSettings)
			priv.Post("/settings/test-notify", h.handleTestNotify)
			priv.Get("/system/status", h.handleSystemStatus)
			priv.Get("/analyzer/status", h.handleAnalyzerStatus)
			priv.Get("/database", h.handleDatabaseOverview)
			priv.Get("/database/tables/{table}", h.handleDatabaseRows)
			priv.Post("/database/cleanup/preview", h.handleDatabaseCleanupPreview)
			priv.Post("/database/cleanup", h.handleDatabaseCleanup)
			h.registerStorageAdminRoutes(priv)
			h.registerRecordingCleanupRoutes(priv)
			h.registerStreamDiagnosticRoutes(priv)
			h.registerRedisAdminRoutes(priv)
			priv.Get("/analyzer/models", h.handleAnalyzerModels)
			priv.Post("/analyzer/models/downloads", h.handleAnalyzerModelDownloads)
			priv.Post("/analyzer/models/devices", h.handleAnalyzerModelDevices)
			priv.Post("/analyzer/models/reload", h.handleReloadAnalyzerModels)
		})
	})

	// Optional static SPA fallback so BFF can also serve web/dist standalone
	if cfg.WebDistDir != "" {
		if info, err := os.Stat(cfg.WebDistDir); err == nil && info.IsDir() {
			r.Get("/*", h.serveSPA(cfg.WebDistDir))
		}
	}

	return r
}

func (h *Handler) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h.refreshAuthentication(r); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "authentication unavailable"})
			return
		}
		if _, ok := h.auth.VerifyRequest(r); !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if !h.cfg.AuthOptional && h.auth.MustChangePassword() && r.URL.Path != "/api/auth/password" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "password change required"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"service":    "bff",
		"uptime_sec": int64(time.Since(h.startedAt).Seconds()),
	})
}

func (h *Handler) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	var outboxPending int
	_ = h.st.DB().QueryRow(`SELECT COUNT(*) FROM notification_outbox WHERE status = 'pending'`).Scan(&outboxPending)
	fmt.Fprintf(w, "bff_uptime_seconds %d\n", int64(time.Since(h.startedAt).Seconds()))
	fmt.Fprintf(w, "outbox_pending %d\n", outboxPending)
	var rulePending, ruleStates, ruleEnabled int
	if h.st.DB().QueryRowContext(r.Context(), `SELECT COUNT(*) FROM rule_matches m LEFT JOIN rule_match_failures f ON f.match_id=m.id WHERE m.completed_at=0 AND COALESCE(f.failed_at,0)=0`).Scan(&rulePending) == nil {
		fmt.Fprintf(w, "rule_matches_pending %d\n", rulePending)
	}
	var ruleFailed int
	if h.st.DB().QueryRowContext(r.Context(), `SELECT COUNT(*) FROM rule_match_failures WHERE failed_at>0`).Scan(&ruleFailed) == nil {
		fmt.Fprintf(w, "rule_matches_failed %d\n", ruleFailed)
	}
	if h.st.DB().QueryRowContext(r.Context(), `SELECT COUNT(*) FROM rule_runtime_state WHERE expires_at>?`, time.Now().UnixMilli()).Scan(&ruleStates) == nil {
		fmt.Fprintf(w, "rule_runtime_states %d\n", ruleStates)
	}
	if h.st.DB().QueryRowContext(r.Context(), `SELECT COUNT(*) FROM alert_rules WHERE enabled=1 AND deleted_at=0`).Scan(&ruleEnabled) == nil {
		fmt.Fprintf(w, "alert_rules_enabled %d\n", ruleEnabled)
	}

	if streams, err := h.st.ListStreams(r.Context()); err == nil {
		for _, s := range streams {
			up := 0
			if s.Enabled {
				up = 1
			}
			fmt.Fprintf(w, "stream_up{stream_id=%q} %d\n", s.ID, up)
		}
	}
	if rows, err := h.st.DB().Query(`SELECT type, COUNT(*) FROM detection_events GROUP BY type`); err == nil {
		for rows.Next() {
			var t string
			var c int
			if rows.Scan(&t, &c) == nil {
				fmt.Fprintf(w, "detection_events_total{type=%q} %d\n", t, c)
			}
		}
		_ = rows.Close()
	}
	if rows, err := h.st.DB().Query(`SELECT event_type, COUNT(*) FROM (SELECT CASE WHEN rule_id LIKE 'ar_%' THEN 'custom' ELSE event_type END AS event_type FROM business_events) AS classified_events GROUP BY event_type`); err == nil {
		for rows.Next() {
			var t string
			var c int
			if rows.Scan(&t, &c) == nil {
				fmt.Fprintf(w, "business_events_total{type=%q} %d\n", t, c)
			}
		}
		_ = rows.Close()
	}
	if rows, err := h.st.DB().Query(`SELECT channel, COUNT(*) FROM notification_outbox WHERE status = 'sent' GROUP BY channel`); err == nil {
		for rows.Next() {
			var ch string
			var c int
			if rows.Scan(&ch, &c) == nil {
				fmt.Fprintf(w, "notify_success_total{channel=%q} %d\n", ch, c)
			}
		}
		_ = rows.Close()
	}
}

func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !h.allowLogin(w, r) {
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := h.refreshAuthentication(r); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "authentication unavailable"})
		return
	}
	version, valid := h.auth.CheckCredentialsVersion(body.Username, body.Password)
	if !valid {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	if err := h.auth.RevokeSession(r); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "could not renew session"})
		return
	}
	session, err := h.auth.IssueSessionForCredential(w, r, body.Username, version)
	if err != nil {
		if errors.Is(err, auth.ErrCredentialChanged) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "credentials changed; sign in again"})
			return
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "could not create session"})
		return
	}
	h.loginSucceeded(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "username": body.Username,
		"must_change_password": !h.cfg.AuthOptional && h.auth.MustChangePassword(),
		"expires_at":           session.ExpiresAt, "session_timeout_minutes": h.auth.SessionTimeoutMinutes(),
	})
}

func (h *Handler) handleLogout(w http.ResponseWriter, r *http.Request) {
	if err := h.auth.RevokeSession(r); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "could not revoke session; try again"})
		return
	}
	h.auth.ClearSessionCookieForRequest(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	if err := h.refreshAuthentication(r); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "authentication unavailable"})
		return
	}
	session, ok := h.auth.RequestSession(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": ok, "username": session.Username,
		"auth_optional":        h.cfg.AuthOptional,
		"must_change_password": ok && !h.cfg.AuthOptional && h.auth.MustChangePassword(),
		"expires_at":           session.ExpiresAt, "session_timeout_minutes": h.auth.SessionTimeoutMinutes(),
	})
}

func (h *Handler) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	username, ok := h.auth.VerifyRequest(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	credential, err := h.st.AdminCredential(r.Context())
	if err != nil || credential.Username != username || !auth.VerifyPassword(credential.PasswordHash, body.CurrentPassword) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "current password is incorrect"})
		return
	}
	if len(body.NewPassword) < 12 || len(body.NewPassword) > 72 || strings.TrimSpace(body.NewPassword) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "new password must be 12 to 72 bytes"})
		return
	}
	if body.CurrentPassword == body.NewPassword {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "new password must differ from current password"})
		return
	}
	newHash, err := auth.HashPassword(body.NewPassword)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not update password"})
		return
	}
	version, err := h.st.ChangeAdminPassword(r.Context(), username, credential.PasswordHash, newHash)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "password changed elsewhere; sign in again"})
		return
	}
	h.auth.SetDatabaseCredential(username, newHash, version, false)
	var session auth.Session
	if h.cfg.AuthOptional {
		session, err = h.auth.IssueSessionForCredential(w, r, username, version)
	} else {
		session, err = h.auth.RenewSessionForCredential(w, r, username, version, nil)
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "password changed; sign in again"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "must_change_password": false,
		"expires_at": session.ExpiresAt, "session_timeout_minutes": h.auth.SessionTimeoutMinutes()})
}

func (h *Handler) handleUpdateStream(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	cur, err := h.st.GetStream(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var body struct {
		Name               string  `json:"name"`
		MiDeviceID         string  `json:"mi_device_id"`
		InternalRTSPURL    string  `json:"internal_rtsp_url"`
		AnalysisResolution *string `json:"analysis_resolution"`
		AnalysisFPS        *int    `json:"analysis_fps"`
		Mode               string  `json:"mode"`
		Enabled            *bool   `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if body.Name != "" {
		cur.Name = body.Name
	}
	if body.MiDeviceID != "" {
		cur.MiDeviceID = body.MiDeviceID
	}
	if body.InternalRTSPURL != "" {
		cur.InternalRTSPURL = body.InternalRTSPURL
	}
	if body.Mode != "" {
		cur.Mode = body.Mode
	}
	if body.Enabled != nil {
		cur.Enabled = *body.Enabled
	}
	if body.AnalysisResolution != nil {
		cur.AnalysisResolution = *body.AnalysisResolution
	}
	if body.AnalysisFPS != nil {
		cur.AnalysisFPS = *body.AnalysisFPS
	}
	if !store.ValidAnalysisResolution(cur.AnalysisResolution) || !store.ValidAnalysisFPS(cur.AnalysisFPS) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid camera analysis settings"})
		return
	}
	if err := h.st.UpsertStream(r.Context(), *cur); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if cur.Enabled {
		_ = h.streamMgr.StartStream(r.Context(), *cur)
	} else {
		h.streamMgr.StopStream(r.Context(), id)
	}
	writeJSON(w, http.StatusOK, cur)
}

func (h *Handler) handleDeleteStream(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	h.streamMgr.StopStream(r.Context(), id)
	if err := h.st.DeleteStream(r.Context(), id); errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
		return
	} else if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": id})
}

func (h *Handler) handleReconnectStream(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	st, err := h.st.GetStream(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := h.streamMgr.StartStream(r.Context(), *st); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stream_id": id})
}

func (h *Handler) handleExportStreams(w http.ResponseWriter, r *http.Request) {
	list, err := h.st.ListStreams(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	type exportItem struct {
		store.Stream
		Presets []store.StreamPreset `json:"presets,omitempty"`
	}
	out := make([]exportItem, 0, len(list))
	for _, s := range list {
		presets, _ := h.st.ListPresets(r.Context(), s.ID)
		out = append(out, exportItem{Stream: s, Presets: presets})
	}
	writeJSON(w, http.StatusOK, map[string]any{"streams": out, "exported_at": time.Now().UnixMilli()})
}

func (h *Handler) handleImportStreams(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Streams []struct {
			ID                 string               `json:"id"`
			Name               string               `json:"name"`
			MiDeviceID         string               `json:"mi_device_id"`
			InternalRTSPURL    string               `json:"internal_rtsp_url"`
			AnalysisResolution string               `json:"analysis_resolution"`
			AnalysisFPS        int                  `json:"analysis_fps"`
			Mode               string               `json:"mode"`
			Enabled            *bool                `json:"enabled"`
			Presets            []store.StreamPreset `json:"presets"`
		} `json:"streams"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	for _, item := range body.Streams {
		if item.ID != "" && item.Name != "" && !validStreamID(item.ID) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "stream id must contain only letters, digits, underscores or hyphens"})
			return
		}
		if !store.ValidAnalysisResolution(item.AnalysisResolution) || !store.ValidAnalysisFPS(item.AnalysisFPS) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid camera analysis settings"})
			return
		}
	}
	imported := 0
	for _, item := range body.Streams {
		if item.ID == "" || item.Name == "" {
			continue
		}
		if item.InternalRTSPURL == "" {
			item.InternalRTSPURL = "mock://" + item.ID
		}
		en := true
		if item.Enabled != nil {
			en = *item.Enabled
		}
		st := store.Stream{
			ID:                 item.ID,
			Name:               item.Name,
			MiDeviceID:         item.MiDeviceID,
			InternalRTSPURL:    item.InternalRTSPURL,
			AnalysisResolution: item.AnalysisResolution,
			AnalysisFPS:        item.AnalysisFPS,
			Mode:               item.Mode,
			Enabled:            en,
		}
		if err := h.st.UpsertStream(r.Context(), st); err == nil {
			imported++
			for _, p := range item.Presets {
				if p.PresetID > 0 && p.Name != "" {
					_ = h.st.UpsertPreset(r.Context(), item.ID, p.PresetID, p.Name)
				}
			}
			if en {
				_ = h.streamMgr.StartStream(r.Context(), st)
			} else {
				h.streamMgr.StopStream(r.Context(), st.ID)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "imported": imported})
}

func (h *Handler) handleListPresets(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	list, err := h.st.ListPresets(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if list == nil {
		list = []store.StreamPreset{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"presets": list})
}

func (h *Handler) handleUpsertPreset(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		PresetID     int    `json:"preset_id"`
		Name         string `json:"name"`
		CaptureONVIF bool   `json:"capture_onvif"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if body.PresetID <= 0 || body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "preset_id (>0) and name are required"})
		return
	}
	if body.CaptureONVIF {
		_, _, _ = h.streamMgr.MovePTZ(r.Context(), id, "set_preset", int32(body.PresetID), 0)
	}
	if err := h.st.UpsertPreset(r.Context(), id, body.PresetID, body.Name); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	list, _ := h.st.ListPresets(r.Context(), id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "presets": list})
}

func (h *Handler) handleDeletePreset(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	pid, err := strconv.Atoi(chi.URLParam(r, "preset_id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid preset_id"})
		return
	}
	_ = h.st.DeletePreset(r.Context(), id, pid)
	list, _ := h.st.ListPresets(r.Context(), id)
	if list == nil {
		list = []store.StreamPreset{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "presets": list})
}

func (h *Handler) handleGotoPreset(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	pid, err := strconv.Atoi(chi.URLParam(r, "preset_id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid preset_id"})
		return
	}
	ok, msg, err := h.streamMgr.MovePTZ(r.Context(), id, "preset", int32(pid), 0)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                ok,
		"message":           msg,
		"preset_id":         pid,
		"calibration_stale": h.streamMgr.IsCalibrationStale(r.Context(), id),
	})
}

func (h *Handler) handleDiscoverCameras(w http.ResponseWriter, r *http.Request) {
	h.proxyMediaJSON(w, r, http.MethodGet, "/discover")
}

func (h *Handler) handleProxyMiCreds(w http.ResponseWriter, r *http.Request) {
	h.proxyMediaJSON(w, r, r.Method, "/mi/creds")
}

func (h *Handler) handleProxyMiDevices(w http.ResponseWriter, r *http.Request) {
	h.proxyMediaJSON(w, r, http.MethodGet, "/mi/devices")
}

func (h *Handler) handleProxyMiLoginStart(w http.ResponseWriter, r *http.Request) {
	h.proxyMediaJSON(w, r, http.MethodPost, "/mi/login/start")
}

func (h *Handler) handleProxyMiSendCode(w http.ResponseWriter, r *http.Request) {
	h.proxyMediaJSON(w, r, http.MethodPost, "/mi/login/send-code")
}

func (h *Handler) handleProxyMiVerify(w http.ResponseWriter, r *http.Request) {
	h.proxyMediaJSON(w, r, http.MethodPost, "/mi/login/verify")
}

func (h *Handler) handleTestNotify(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UnixMilli()
	err := h.consumer.MaterializeBusinessEvent(
		r.Context(),
		"cam1",
		&rules.Candidate{
			EventType: "test_alert",
			Severity:  "low",
			Summary:   "Web 控制台测试告警通知（链路正常）",
			DedupKey:  fmt.Sprintf("test_%d", now),
		},
		fmt.Sprintf("de_test_%d", now),
		now,
		now,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) proxyMediaJSON(w http.ResponseWriter, r *http.Request, method, path string) {
	target := h.internalMediaURL(path, "")
	if target == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "invalid media HTTP configuration"})
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), method, target.String(), r.Body)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not prepare media request"})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.cfg.MediaServiceTokenValue())
	resp, err := doServiceRequest(serviceHTTPClient(12*time.Second), req, "media")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "media service unavailable"})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "unexpected redirect from media service"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (h *Handler) handleListOutbox(w http.ResponseWriter, r *http.Request) {
	items, err := h.st.ListOutbox(r.Context(), 50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if items == nil {
		items = []store.OutboxItem{}
	}
	for i := range items {
		if items[i].Channel == "webhook" || items[i].Channel == "feishu" {
			// Older delivery errors can contain a complete credential URL.
			items[i].LastError = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleRetryOutbox(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.st.RetryOutboxItem(r.Context(), id); errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "outbox item not found"})
		return
	} else if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (h *Handler) handleListStreams(w http.ResponseWriter, r *http.Request) {
	list, err := h.st.ListStreams(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	type streamView struct {
		store.Stream
		CalibrationStale   bool `json:"calibration_stale"`
		CalibrationVersion int  `json:"calibration_version"`
		AnalysisActive     bool `json:"analysis_active"`
	}
	out := make([]streamView, 0, len(list))
	for _, s := range list {
		calVer := 0
		if cal, err := h.st.GetLatestCalibration(r.Context(), s.ID); err == nil {
			calVer = cal.Version
		}
		out = append(out, streamView{
			Stream:             s,
			CalibrationStale:   h.streamMgr.IsCalibrationStale(r.Context(), s.ID),
			CalibrationVersion: calVer,
			AnalysisActive:     h.streamMgr.AnalysisActive(r.Context(), s.ID),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"streams": out})
}

func (h *Handler) handleCreateStream(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID                 string `json:"id"`
		Name               string `json:"name"`
		MiDeviceID         string `json:"mi_device_id"`
		InternalRTSPURL    string `json:"internal_rtsp_url"`
		AnalysisResolution string `json:"analysis_resolution"`
		AnalysisFPS        int    `json:"analysis_fps"`
		Mode               string `json:"mode"`
		Enabled            *bool  `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if body.ID == "" || body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id and name are required"})
		return
	}
	if !validStreamID(body.ID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "stream id must contain only letters, digits, underscores or hyphens"})
		return
	}
	if body.InternalRTSPURL == "" {
		body.InternalRTSPURL = "mock://" + body.ID
	}
	if body.AnalysisResolution == "" {
		body.AnalysisResolution = "original"
	}
	if !store.ValidAnalysisResolution(body.AnalysisResolution) || !store.ValidAnalysisFPS(body.AnalysisFPS) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid camera analysis settings"})
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	st := store.Stream{
		ID:                 body.ID,
		Name:               body.Name,
		MiDeviceID:         body.MiDeviceID,
		InternalRTSPURL:    body.InternalRTSPURL,
		AnalysisResolution: body.AnalysisResolution,
		AnalysisFPS:        body.AnalysisFPS,
		Mode:               body.Mode,
		Enabled:            enabled,
	}
	if err := h.st.UpsertStream(r.Context(), st); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if enabled {
		_ = h.streamMgr.StartStream(r.Context(), st)
	}
	created, _ := h.st.GetStream(r.Context(), st.ID)
	writeJSON(w, http.StatusCreated, created)
}

func (h *Handler) handleGetStream(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	st, err := h.st.GetStream(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stream":            st,
		"calibration_stale": h.streamMgr.IsCalibrationStale(r.Context(), id),
	})
}

func (h *Handler) handlePTZ(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		Command     string  `json:"command"`
		PresetID    int32   `json:"preset_id"`
		DurationSec float32 `json:"duration_sec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	ok, msg, err := h.streamMgr.MovePTZ(r.Context(), id, body.Command, body.PresetID, body.DurationSec)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                ok,
		"message":           msg,
		"calibration_stale": h.streamMgr.IsCalibrationStale(r.Context(), id),
	})
}

func (h *Handler) handleMode(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	switch body.Mode {
	case "away", "home", "pet", "night":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode must be away|home|pet|night"})
		return
	}
	if err := h.st.UpdateStreamMode(r.Context(), id, body.Mode); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stream_id": id, "mode": body.Mode})
}

func (h *Handler) handleAnalysisSettings(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	current, err := h.st.GetStream(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "stream unavailable"})
		return
	}
	var body struct {
		AnalysisResolution *string `json:"analysis_resolution"`
		AnalysisFPS        *int    `json:"analysis_fps"`
	}
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body.AnalysisResolution == nil && body.AnalysisFPS == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "analysis_resolution or analysis_fps is required"})
		return
	}
	if body.AnalysisResolution != nil {
		if !store.ValidAnalysisResolution(*body.AnalysisResolution) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "analysis_resolution must be original, 1080p, 720p, 480p or 360p"})
			return
		}
		current.AnalysisResolution = *body.AnalysisResolution
	}
	if body.AnalysisFPS != nil {
		if !store.ValidAnalysisFPS(*body.AnalysisFPS) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "analysis_fps must be 0 or 1..15"})
			return
		}
		current.AnalysisFPS = *body.AnalysisFPS
	}
	active := h.streamMgr != nil && h.streamMgr.AnalysisActive(r.Context(), id)
	if err := h.st.UpsertStream(r.Context(), *current); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save analysis settings"})
		return
	}
	if active {
		if err := h.streamMgr.ReloadAnalysis(r.Context(), *current); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "analysis settings were saved, but the running analysis could not be restarted", "configuration_saved": true, "analysis_active": true})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stream": current, "analysis_active": active})
}

func (h *Handler) handleSetAnalysis(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if body.Enabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enabled is required"})
		return
	}
	st, err := h.st.GetStream(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if !st.Enabled {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "stream disabled"})
		return
	}
	if *body.Enabled {
		if err := h.streamMgr.StartAnalysis(r.Context(), *st); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
	} else {
		if err := h.streamMgr.StopAnalysis(r.Context(), id); err != nil {
			message := "未能确认停止分析，请重试"
			if !h.streamMgr.AnalysisActive(r.Context(), id) {
				message = "已保存停止设置，后台将重试关闭分析会话"
			}
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"error": message, "analysis_active": h.streamMgr.AnalysisActive(r.Context(), id),
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"stream_id":       id,
		"analysis_active": h.streamMgr.AnalysisActive(r.Context(), id),
	})
}

func (h *Handler) handleStreamDetections(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if r.URL.Query().Has("from") || r.URL.Query().Has("to") || r.URL.Query().Has("cursor") {
		h.handleHistoricalDetections(w, r, id)
		return
	}
	typeQ := r.URL.Query().Get("type")
	windowMS := int64(5000)
	if v := r.URL.Query().Get("window_ms"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			windowMS = n
		}
	}
	limit := 10
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 20 {
		limit = 20
	}
	since := time.Now().UnixMilli() - windowMS
	confidenceThreshold := h.st.ConfidenceThreshold(r.Context())
	rows, err := h.st.ListRecentDetections(r.Context(), id, typeQ, since, limit, confidenceThreshold)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	h.writeStreamDetections(w, r, id, rows, confidenceThreshold, nil)
}

func (h *Handler) writeStreamDetections(w http.ResponseWriter, r *http.Request, id string, rows []store.DetectionEventRow, confidenceThreshold float64, extra map[string]any) {
	type detItem struct {
		EventID    string         `json:"event_id"`
		SessionID  string         `json:"session_id"`
		Type       string         `json:"type"`
		Confidence float64        `json:"confidence"`
		BBox       map[string]any `json:"bbox"`
		TrackID    string         `json:"track_id"`
		WallTimeMS int64          `json:"wall_time_ms"`
		Payload    map[string]any `json:"payload"`
	}
	items := make([]detItem, 0, len(rows))
	for _, row := range rows {
		var bbox map[string]any
		if row.BBoxJSON != "" {
			_ = json.Unmarshal([]byte(row.BBoxJSON), &bbox)
		}
		var payload map[string]any
		_ = json.Unmarshal([]byte(row.PayloadJSON), &payload)
		items = append(items, detItem{
			EventID:    row.EventID,
			SessionID:  row.SessionID,
			Type:       row.Type,
			Confidence: row.Confidence,
			BBox:       bbox,
			TrackID:    row.TrackID,
			WallTimeMS: row.WallTimeMS,
			Payload:    payload,
		})
	}
	response := map[string]any{
		"detections":           items,
		"analysis_active":      h.streamMgr.AnalysisActive(r.Context(), id),
		"confidence_threshold": confidenceThreshold,
	}
	for key, value := range extra {
		response[key] = value
	}
	writeJSON(w, http.StatusOK, response)
}

func (h *Handler) handleListCalibrations(w http.ResponseWriter, r *http.Request) {
	streams, err := h.st.ListStreams(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	type calItem struct {
		StreamID    string             `json:"stream_id"`
		StreamName  string             `json:"stream_name"`
		Stale       bool               `json:"stale"`
		SnapshotURL *string            `json:"snapshot_url"`
		Calibration *store.Calibration `json:"calibration"`
	}
	items := make([]calItem, 0, len(streams))
	for _, s := range streams {
		latest, err := h.st.GetLatestCalibration(r.Context(), s.ID)
		if errors.Is(err, sql.ErrNoRows) {
			latest = nil
		} else if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		var snapURL *string
		if latest != nil {
			snapURL = snapshotURLPtr(latest.SnapshotRef)
		}
		items = append(items, calItem{
			StreamID:    s.ID,
			StreamName:  s.Name,
			Stale:       h.streamMgr.IsCalibrationStale(r.Context(), s.ID),
			SnapshotURL: snapURL,
			Calibration: latest,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleStreamCalibrations(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	rows, err := h.st.ListCalibrations(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if rows == nil {
		rows = []store.Calibration{}
	}
	type calVersionItem struct {
		store.Calibration
		SnapshotURL *string `json:"snapshot_url"`
	}
	items := make([]calVersionItem, 0, len(rows))
	for _, c := range rows {
		items = append(items, calVersionItem{
			Calibration: c,
			SnapshotURL: snapshotURLPtr(c.SnapshotRef),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) mediaPublicBaseForRequest(r *http.Request) string {
	base := strings.TrimRight(h.cfg.MediaPublicBase, "/")
	if base != "" && base != "auto" && !strings.Contains(base, "127.0.0.1") && !strings.Contains(base, "localhost") {
		return base
	}
	port := "8091"
	if u, err := url.Parse(base); err == nil && u.Port() != "" {
		port = u.Port()
	}
	host := r.Host
	if hOnly, _, err := net.SplitHostPort(r.Host); err == nil && hOnly != "" {
		host = hOnly
	}
	if host == "" {
		host = "127.0.0.1"
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(strings.Trim(host, "[]"), port)
}

func (h *Handler) handleLiveToken(w http.ResponseWriter, r *http.Request) {
	settings, err := h.loadMediaAccess(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media access settings unavailable"})
		return
	}
	id := chi.URLParam(r, "id")
	tok, exp := h.auth.IssueLiveToken(id, 60)
	mediaBase := h.mediaPublicBaseForRequest(r)
	liveBase := mediaBase + "/live/"
	if settings.ProxyEnabled {
		liveBase = "/api/live/"
	}
	query := url.Values{"stream_id": {id}, "token": {tok}}.Encode()
	webrtcQuery := url.Values{"src": {id}, "token": {tok}}.Encode()
	writeJSON(w, http.StatusOK, map[string]any{
		"stream_id":  id,
		"token":      tok,
		"expires_at": exp,
		"webrtc_url": mediaBase + "/webrtc?" + webrtcQuery,
		"mp4_url":    liveBase + "mp4?" + query,
		"mjpeg_url":  liveBase + "mjpeg?" + query,
		"frame_url":  liveBase + "frame?" + query,
	})
}

func (h *Handler) handleLiveSnapshot(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	purpose := mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_UNSPECIFIED
	kind := "snapshot"
	switch r.URL.Query().Get("purpose") {
	case "", "snapshot":
	case "calibration":
		purpose = mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_CALIBRATION
		kind = "calibration"
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "purpose must be snapshot or calibration"})
		return
	}
	if h.mediaClient == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media client unavailable"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	ack, err := h.mediaClient.GetSnapshot(ctx, &mediav1.GetSnapshotRequest{
		StreamId: id,
		Pts:      time.Now().UnixMilli(),
		Purpose:  purpose,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	refID := "ref_snap_" + randHex(5)
	if err := h.st.InsertMediaRef(r.Context(), store.MediaRef{
		RefID:     refID,
		StreamID:  id,
		Kind:      kind,
		Path:      ack.Path,
		CreatedAt: time.Now().UnixMilli(),
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save snapshot reference"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ref_id":       refID,
		"snapshot_url": "/api/media/" + refID,
		"wall_time_ms": ack.WallTimeMs,
	})
}

func (h *Handler) handleSegments(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var fromMS, toMS int64
	for name, value := range map[string]*int64{"from": &fromMS, "to": &toMS} {
		if raw := r.URL.Query().Get(name); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || parsed < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": name + " must be a non-negative Unix timestamp in milliseconds"})
				return
			}
			*value = parsed
		}
	}
	if toMS > 0 && fromMS > toMS {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "from must not be after to"})
		return
	}
	if h.mediaClient == nil {
		writeJSON(w, http.StatusOK, map[string]any{"segments": []any{}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	res, err := h.mediaClient.QuerySegments(ctx, &mediav1.QuerySegmentsRequest{
		StreamId:   id,
		FromWallMs: fromMS,
		ToWallMs:   toMS,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	type segItem struct {
		SegmentID   string `json:"segment_id"`
		StreamID    string `json:"stream_id"`
		StartWallMS int64  `json:"start_wall_ms"`
		EndWallMS   int64  `json:"end_wall_ms"`
		Codec       string `json:"codec"`
		MIMEType    string `json:"mime_type"`
		MediaURL    string `json:"media_url"`
	}
	items := make([]segItem, 0, len(res.Segments))
	for _, s := range res.Segments {
		if s == nil || s.StreamId != id {
			continue
		}
		mimeType := "video/mp4"
		if s.Codec == "mjpeg-mock" || strings.EqualFold(filepath.Ext(s.Path), ".jpg") || strings.EqualFold(filepath.Ext(s.Path), ".jpeg") {
			mimeType = "image/jpeg"
		}
		refID := "ref_" + s.SegmentId
		available, err := h.st.EnsureSegmentMediaRef(ctx, s.SegmentId, store.MediaRef{
			RefID:       refID,
			StreamID:    s.StreamId,
			Path:        s.Path,
			StartWallMS: s.StartWallMs,
			EndWallMS:   s.EndWallMs,
			CreatedAt:   time.Now().UnixMilli(),
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not prepare playback media"})
			return
		}
		if !available {
			continue
		}
		items = append(items, segItem{
			SegmentID:   s.SegmentId,
			StreamID:    s.StreamId,
			StartWallMS: s.StartWallMs,
			EndWallMS:   s.EndWallMs,
			Codec:       s.Codec,
			MIMEType:    mimeType,
			MediaURL:    "/api/media/" + refID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"segments": items})
}

func (h *Handler) handleGetCalibration(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	cal, err := h.st.GetLatestCalibration(r.Context(), id)
	stale := h.streamMgr.IsCalibrationStale(r.Context(), id)
	pending, pendingErr := h.st.CalibrationPending(r.Context(), id)
	pending = pending || pendingErr != nil
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusOK, map[string]any{
			"stream_id":     id,
			"version":       0,
			"resolution_w":  640,
			"resolution_h":  360,
			"polygons":      map[string]any{},
			"snapshot_url":  nil,
			"stale":         stale,
			"retry_pending": pending,
		})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stream_id":     cal.StreamID,
		"version":       cal.Version,
		"preset_id":     cal.PresetID,
		"resolution_w":  cal.ResolutionW,
		"resolution_h":  cal.ResolutionH,
		"polygons":      cal.Polygons,
		"snapshot_url":  snapshotURLPtr(cal.SnapshotRef),
		"created_at":    cal.CreatedAt,
		"stale":         stale,
		"retry_pending": pending,
	})
}

func (h *Handler) handlePutCalibration(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := h.st.GetStream(r.Context(), id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "camera not found"})
		return
	}
	var body struct {
		PresetID    int            `json:"preset_id"`
		ResolutionW int            `json:"resolution_w"`
		ResolutionH int            `json:"resolution_h"`
		Polygons    map[string]any `json:"polygons"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		writeJSON(w, 400, map[string]string{"error": "expected one calibration object"})
		return
	}
	if body.ResolutionW <= 0 {
		body.ResolutionW = 640
	}
	if body.ResolutionH <= 0 {
		body.ResolutionH = 360
	}
	if body.Polygons == nil {
		body.Polygons = map[string]any{}
	}
	previous, err := h.st.GetLatestCalibration(r.Context(), id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 500, map[string]string{"error": "could not read calibration"})
		return
	}
	version := 1
	if previous != nil {
		version = previous.Version + 1
	}
	body.Polygons, err = store.PrepareCalibrationZones(id, version, body.Polygons, previous)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err = h.validateReferencedZones(r, id, body.Polygons); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	viewObservedAt := time.Now().UnixMilli()
	// Try to capture a snapshot from media to store as the base image for this
	// calibration version. If media is unavailable or fails, snapshotRef stays
	// empty and the save still proceeds.
	snapshotRef := ""
	if h.mediaClient != nil {
		snapCtx, snapCancel := context.WithTimeout(r.Context(), 5*time.Second)
		ack, snapErr := h.mediaClient.GetSnapshot(snapCtx, &mediav1.GetSnapshotRequest{
			StreamId: id,
			Pts:      time.Now().UnixMilli(),
			Purpose:  mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_CALIBRATION,
		})
		snapCancel()
		if snapErr == nil && ack.Path != "" {
			refID := "ref_cal_" + randHex(6)
			_ = h.st.InsertMediaRef(r.Context(), store.MediaRef{
				RefID:     refID,
				StreamID:  id,
				Kind:      "calibration",
				Path:      ack.Path,
				CreatedAt: time.Now().UnixMilli(),
			})
			snapshotRef = refID
		}
	}
	cal, err := h.st.SaveCalibrationForApply(r.Context(), id, body.PresetID, body.ResolutionW, body.ResolutionH, body.Polygons, snapshotRef)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := h.st.ResolvePatrolWindows(r.Context(), cal.StreamID, viewObservedAt); err != nil {
		log.Printf("[patrol] could not resolve calibration window reason=%T", err)
	}
	h.applySavedCalibration(w, r, cal)
}

func (h *Handler) applySavedCalibration(w http.ResponseWriter, r *http.Request, cal *store.Calibration) {
	pending, applyErr := h.streamMgr.ClearCalibrationStale(r.Context(), cal.StreamID, cal.Version)
	response := map[string]any{
		"stream_id":           cal.StreamID,
		"version":             cal.Version,
		"preset_id":           cal.PresetID,
		"resolution_w":        cal.ResolutionW,
		"resolution_h":        cal.ResolutionH,
		"polygons":            cal.Polygons,
		"snapshot_url":        snapshotURLPtr(cal.SnapshotRef),
		"configuration_saved": true,
		"retry_pending":       pending,
		"stale":               pending,
	}
	if applyErr != nil {
		response["error"] = "calibration was saved but is not yet active"
		response["retry_pending"] = true
		response["stale"] = true
		writeJSON(w, http.StatusBadGateway, response)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (h *Handler) handleListEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Has("page") || q.Has("page_size") || q.Has("include_visits") || q.Has("zone_id") || q.Get("type") == store.RuleVisitEventType {
		h.handleListEventPage(w, r)
		return
	}
	fromMS, _ := strconv.ParseInt(q.Get("from"), 10, 64)
	toMS, _ := strconv.ParseInt(q.Get("to"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	evs, err := h.st.ListBusinessEvents(r.Context(), q.Get("stream_id"), q.Get("type"), fromMS, toMS, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if evs == nil {
		evs = []store.BusinessEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

func (h *Handler) handleGetEvent(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	from, to, err := eventTimeRange(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ev, err := h.st.GetFilteredTimelineEvent(r.Context(), id, from, to)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "event not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, ev)
}

func (h *Handler) handleUpdateEvent(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if body.Status == "" {
		body.Status = "acked"
	}
	switch body.Status {
	case "acked", "confirmed", "false_positive":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "status must be acked, confirmed or false_positive"})
		return
	}
	if err := h.st.UpdateBusinessEventStatus(r.Context(), id, body.Status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "event not found"})
		} else {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not update event status"})
		}
		return
	}
	if body.Status == "false_positive" {
		if ev, err := h.st.GetBusinessEvent(r.Context(), id); err == nil {
			cell := "c0_0"
			if len(ev.DetectionEventIDs) > 0 {
				var bboxRaw string
				_ = h.st.DB().QueryRowContext(r.Context(),
					`SELECT COALESCE(bbox_json,'') FROM detection_events WHERE event_id = ?`,
					ev.DetectionEventIDs[0],
				).Scan(&bboxRaw)
				var bb rules.BBox
				if json.Unmarshal([]byte(bboxRaw), &bb) == nil {
					cell = rules.CellOf(&bb)
				}
			}
			_ = h.st.RecordFalsePositive(r.Context(), ev.StreamID, ev.EventType, cell, ev.ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "status": body.Status})
}

func (h *Handler) handleClearEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusGone, map[string]string{
		"error":       store.ErrEventClearDeprecated.Error(),
		"code":        "event_clear_deprecated",
		"preview_url": "/api/database/cleanup/preview",
	})
}

func (h *Handler) handleSSE(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	ch := h.sse.Subscribe()
	defer h.sse.Unsubscribe(ch)

	_, _ = fmt.Fprintf(w, ": connected\n\n")
	if lastID := r.Header.Get("Last-Event-ID"); lastID != "" {
		for _, rec := range h.sse.ReplayAfter(lastID) {
			_, _ = fmt.Fprintf(w, "id: %s\nevent: business_event\ndata: %s\n\n", rec.ID, string(rec.Raw))
		}
	}
	flusher.Flush()

	validSession := func() bool {
		if h.refreshAuthentication(r) != nil {
			return false
		}
		_, ok := h.auth.VerifyRequest(r)
		return ok && (h.cfg.AuthOptional || !h.auth.MustChangePassword())
	}
	// Recheck revocation, credential changes and timeout during an open stream.
	checkSession := time.NewTicker(time.Second)
	defer checkSession.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-checkSession.C:
			if !validSession() {
				return
			}
		case rec, ok := <-ch:
			if !ok {
				return // A slow subscriber reconnects and replays from its last ID.
			}
			if !validSession() {
				return
			}
			_, _ = fmt.Fprintf(w, "id: %s\nevent: business_event\ndata: %s\n\n", rec.ID, string(rec.Raw))
			flusher.Flush()
		case <-heartbeat.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (h *Handler) handleDailyReport(w http.ResponseWriter, r *http.Request) {
	date := r.URL.Query().Get("date")
	rep, err := h.reporter.Generate(r.Context(), date)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (h *Handler) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	obj, err := h.loadNotificationSettings(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "无法读取通知设置"})
		return
	}
	writeJSON(w, http.StatusOK, publicNotificationSettings(obj))
}

func (h *Handler) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var obj map[string]any
	if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if obj == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "settings must be a JSON object"})
		return
	}
	if value, ok := obj["retain_days"]; ok {
		days, validType := value.(float64)
		if !validType || days < 1 || days > 3650 || days != float64(int(days)) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "retain_days must be an integer between 1 and 3650"})
			return
		}
	}
	thresholdValue, updatesThreshold := obj["confidence_threshold"]
	if updatesThreshold {
		threshold, validType := thresholdValue.(float64)
		if !validType || !store.ValidConfidenceThreshold(threshold) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "confidence_threshold must be a number between 0 and 1"})
			return
		}
	}
	_, updatesFPS := obj["analysis_fps"]
	_, updatesDetectors := obj["enabled_detectors"]
	status, err := h.saveNotificationSettings(r.Context(), obj)
	if err != nil {
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	if updatesThreshold || updatesFPS || updatesDetectors {
		h.startBackground(h.streamMgr.BootstrapStreams)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": publicNotificationSettings(obj)})
}

func (h *Handler) handleGetAlertSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := rules.LoadAlertSettings(r.Context(), h.st)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "告警配置暂不可用，请稍后重试"})
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (h *Handler) handlePutAlertSettings(w http.ResponseWriter, r *http.Request) {
	current, err := rules.LoadAlertSettings(r.Context(), h.st)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "告警配置暂不可用，未保存更改"})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "could not read settings"})
		return
	}
	settings, err := rules.MergeAlertSettings(current, raw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := rules.SaveAlertSettings(r.Context(), h.st, settings, h.ruleActor(r)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func ctxOrReq(r *http.Request) context.Context {
	return r.Context()
}

func (h *Handler) handleSystemStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	redisOK := false
	if h.rdb != nil && h.rdb.Ping(ctx).Err() == nil {
		redisOK = true
	}

	mediaStatus := map[string]any{"status": "unreachable"}
	if h.mediaClient != nil {
		if ack, err := h.mediaClient.Health(ctx, &commonv1.Empty{}); err == nil {
			mediaStatus = map[string]any{
				"status":     ack.Status,
				"uptime_sec": ack.UptimeSec,
				"details":    ack.Details,
			}
		}
	}

	analyzerStatus := map[string]any{"status": "unreachable"}
	if h.analyzerClient != nil {
		if ack, err := h.analyzerClient.Health(ctx, &commonv1.Empty{}); err == nil {
			analyzerStatus = map[string]any{
				"status":     ack.Status,
				"uptime_sec": ack.UptimeSec,
				"details":    ack.Details,
			}
		}
	}

	status := map[string]any{
		"bff": map[string]any{
			"status":     "ok",
			"uptime_sec": int64(time.Since(h.startedAt).Seconds()),
		},
		"media":    mediaStatus,
		"analyzer": analyzerStatus,
		"redis": map[string]any{
			"status":   ternary(redisOK, "ok", "down"),
			"embedded": h.cfg.EmbeddedRedis,
			"addr":     h.cfg.RedisAddr,
		},
		"database": map[string]any{"status": "ok", "driver": h.st.Driver()},
	}
	if h.st.Driver() == "sqlite" {
		status["sqlite"] = map[string]any{"status": "ok", "path": h.st.DBPath()}
	}
	writeJSON(w, http.StatusOK, status)
}

func (h *Handler) serveSPA(distDir string) http.HandlerFunc {
	fs := http.FileServer(http.Dir(distDir))
	return func(w http.ResponseWriter, r *http.Request) {
		p := filepath.Join(distDir, filepath.Clean(r.URL.Path))
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			fs.ServeHTTP(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(distDir, "index.html"))
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// Some older records already stored the API URL instead of a bare reference.
func snapshotURLPtr(ref string) *string {
	if ref == "" {
		return nil
	}
	u := "/api/media/" + strings.TrimPrefix(ref, "/api/media/")
	return &u
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func validStreamID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func ternary(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

var _ = strings.TrimSpace
