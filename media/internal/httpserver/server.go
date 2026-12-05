package httpserver

import (
	"crypto/hmac"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/discover"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/miaccount"
	"github.com/ding-butler/mi-butler/media/internal/onvif"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
	"github.com/ding-butler/mi-butler/media/internal/signer"
	"github.com/ding-butler/mi-butler/media/internal/storage"
)

type Server struct {
	cfg          config.Config
	rtc          *go2rtc.Manager
	mi           *miaccount.Manager
	ptz          *onvif.Client
	rec          *recorder.Recorder
	sig          *signer.Signer
	startedAt    time.Time
	storageAdmin *storage.Admin
}

func New(cfg config.Config, rtc *go2rtc.Manager, mi *miaccount.Manager, ptz *onvif.Client, rec *recorder.Recorder, sig *signer.Signer) http.Handler {
	s := &Server{
		cfg:       cfg,
		rtc:       rtc,
		mi:        mi,
		ptz:       ptz,
		rec:       rec,
		sig:       sig,
		startedAt: time.Now(),
	}
	if rec != nil {
		s.storageAdmin = storage.NewAdmin(rec.Storage(), rec.MediaReferenced)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/files/", s.handleSignedFile)
	mux.HandleFunc("/live/mjpeg", s.handleLiveMJPEG)
	mux.HandleFunc("/live/frame", s.handleLiveFrame)
	mux.HandleFunc("/live/mp4", s.handleLiveMP4)
	mux.HandleFunc("/webrtc", s.handleWebRTC)
	mux.HandleFunc("/discover", s.handleDiscover)
	mux.HandleFunc("/mi/creds", s.handleMiCreds)
	mux.HandleFunc("/mi/devices", s.handleMiDevices)
	mux.HandleFunc("/mi/login/start", s.handleMiLoginStart)
	mux.HandleFunc("/mi/login/send-code", s.handleMiSendCode)
	mux.HandleFunc("/mi/login/verify", s.handleMiVerifyCode)
	mux.HandleFunc("/storage", s.handleStorageOverview)
	mux.HandleFunc("/storage/objects", s.handleStorageObjects)
	mux.HandleFunc("/storage/cleanup/preview", s.handleStorageCleanupPreview)
	mux.HandleFunc("/storage/cleanup", s.handleStorageCleanup)
	return withCORS(s.requireManagementAuth(mux))
}

// Management calls come through the authenticated BFF. Media links retain
// their own short-lived signatures and live tokens.
func (s *Server) requireManagementAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/discover" || strings.HasPrefix(r.URL.Path, "/mi/") || r.URL.Path == "/storage" || strings.HasPrefix(r.URL.Path, "/storage/") {
			want := "Bearer " + s.cfg.SignSecret
			if s.cfg.SignSecret == "" || !hmac.Equal([]byte(r.Header.Get("Authorization")), []byte(want)) {
				w.Header().Set("WWW-Authenticate", "Bearer")
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":     "ok",
		"service":    "media",
		"uptime_sec": int64(time.Since(s.startedAt).Seconds()),
		"go2rtc":     s.rtc.IsRunning(),
		"streams":    len(s.rtc.Streams()),
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	for _, st := range s.rtc.Streams() {
		fmt.Fprintf(w, "stream_up{stream_id=%q} 1\n", st.StreamID)
	}
	fmt.Fprintf(w, "media_uptime_seconds %d\n", int64(time.Since(s.startedAt).Seconds()))
}

func (s *Server) handleSignedFile(w http.ResponseWriter, r *http.Request) {
	relPath := strings.TrimPrefix(r.URL.Path, "/files/")
	if !mediapath.Valid(relPath) {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	exp := r.URL.Query().Get("expires")
	sig := r.URL.Query().Get("sig")
	if !s.sig.VerifyPath(relPath, exp, sig) {
		http.Error(w, "forbidden: invalid or expired signature", http.StatusForbidden)
		return
	}
	dataRoot := filepath.Dir(s.cfg.RecordDir)
	root, err := os.OpenRoot(dataRoot)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer root.Close()
	file, err := root.Open(filepath.FromSlash(relPath))
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}

// handleLiveFrame returns a single JPEG frame (analyzer snapshot or synthetic
// fallback). Unlike the long-lived MJPEG stream, this is a short request, so
// browsers never leak accumulated connections when switching cameras.
func (s *Server) handleLiveFrame(w http.ResponseWriter, r *http.Request) {
	streamID := r.URL.Query().Get("stream_id")
	token := r.URL.Query().Get("token")
	if streamID == "" || !s.sig.VerifyLiveToken(streamID, token) {
		http.Error(w, "forbidden: invalid or expired live token", http.StatusForbidden)
		return
	}
	var frame []byte
	if s.rec != nil {
		if realJpg, ok := s.rec.FetchAnalyzerSnapshot(r.Context(), streamID); ok {
			frame = realJpg
		}
	}
	if len(frame) == 0 {
		pan, tilt := s.ptz.Position(streamID)
		var err error
		frame, err = recorder.RenderSyntheticFrame(streamID, time.Now(), pan, tilt)
		if err != nil {
			http.Error(w, "no frame available", http.StatusServiceUnavailable)
			return
		}
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(frame)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(frame)
}

func (s *Server) handleLiveMJPEG(w http.ResponseWriter, r *http.Request) {
	streamID := r.URL.Query().Get("stream_id")
	token := r.URL.Query().Get("token")
	if streamID == "" || !s.sig.VerifyLiveToken(streamID, token) {
		http.Error(w, "forbidden: invalid or expired live token", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	w.Header().Set("Cache-Control", "no-store")
	flusher, _ := w.(http.Flusher)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		var frame []byte
		if s.rec != nil {
			if realJpg, ok := s.rec.FetchAnalyzerSnapshot(r.Context(), streamID); ok {
				frame = realJpg
			}
		}
		if len(frame) == 0 {
			pan, tilt := s.ptz.Position(streamID)
			var err error
			frame, err = recorder.RenderSyntheticFrame(streamID, time.Now(), pan, tilt)
			if err != nil {
				return
			}
		}
		_, err := fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame))
		if err != nil {
			return
		}
		if _, err := w.Write(frame); err != nil {
			return
		}
		if _, err := io.WriteString(w, "\r\n"); err != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) handleLiveMP4(w http.ResponseWriter, r *http.Request) {
	streamID := r.URL.Query().Get("stream_id")
	token := r.URL.Query().Get("token")
	if streamID == "" || !s.sig.VerifyLiveToken(streamID, token) {
		http.Error(w, "forbidden: invalid or expired live token", http.StatusForbidden)
		return
	}
	if !s.rtc.IsRunning() {
		http.Error(w, "go2rtc not running", http.StatusServiceUnavailable)
		return
	}
	target, _ := url.Parse(s.rtc.APIBaseURL())
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	r.URL.Path = "/api/stream.mp4"
	q := url.Values{}
	q.Set("src", streamID)
	r.URL.RawQuery = q.Encode()
	proxy.ServeHTTP(w, r)
}

func (s *Server) handleWebRTC(w http.ResponseWriter, r *http.Request) {
	streamID := r.URL.Query().Get("src")
	token := r.URL.Query().Get("token")
	if streamID == "" || !s.sig.VerifyLiveToken(streamID, token) {
		http.Error(w, "forbidden: invalid or expired live token", http.StatusForbidden)
		return
	}
	if s.rtc.IsRunning() {
		target, _ := url.Parse(s.rtc.APIBaseURL())
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.ModifyResponse = func(resp *http.Response) error {
			if resp.StatusCode >= 500 {
				resp.StatusCode = http.StatusBadGateway
			}
			return nil
		}
		r.URL.Path = "/api/webrtc"
		proxy.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"mock_mode": true,
		"message":   "go2rtc not running; use /live/mjpeg fallback",
		"mjpeg_url": fmt.Sprintf("/live/mjpeg?stream_id=%s&token=%s", streamID, token),
	})
}

func (s *Server) handleDiscover(w http.ResponseWriter, r *http.Request) {
	cams := discover.ScanLAN(r.Context())
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"cameras": cams})
}

func (s *Server) handleMiCreds(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		c, err := s.mi.LoadCreds()
		if err != nil && !os.IsNotExist(err) {
			http.Error(w, "could not load Xiaomi credentials", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"configured": err == nil && c != nil && c.UserID != "",
			"user_id": func() string {
				if c != nil {
					return c.UserID
				}
				return ""
			}(),
		})
		return
	}
	if r.Method == http.MethodPost {
		var c miaccount.Creds
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := s.mi.SaveCreds(c); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = s.rtc.SetXiaomiAuth(c.UserID, c.PassToken)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		return
	}
	if r.Method == http.MethodDelete {
		if err := s.mi.ClearCreds(); err != nil {
			http.Error(w, "could not clear Xiaomi credentials", http.StatusInternalServerError)
			return
		}
		_ = s.rtc.SetXiaomiAuth("", "")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		return
	}
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func (s *Server) handleMiLoginStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Force    bool   `json:"force"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	st, err := s.mi.StartLogin(body.Username, body.Password, body.Force)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if st.Status == "ok" {
		if c, err := s.mi.LoadCreds(); err == nil {
			_ = s.rtc.SetXiaomiAuth(c.UserID, c.PassToken)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(st)
}

func (s *Server) handleMiSendCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st, err := s.mi.Send2FACode()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(st)
}

func (s *Server) handleMiVerifyCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	st, err := s.mi.Verify2FACode(body.Code)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if st.Status == "ok" {
		if c, err := s.mi.LoadCreds(); err == nil {
			_ = s.rtc.SetXiaomiAuth(c.UserID, c.PassToken)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(st)
}

func (s *Server) handleMiDevices(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	devs, err := s.mi.ListDevices("cn")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "devices": []any{}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"devices": devs})
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
