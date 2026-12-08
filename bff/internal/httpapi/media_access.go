package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/go-chi/chi/v5"
)

const mediaProxySetting = "media_proxy_enabled"

type mediaAccessSettings struct {
	ProxyEnabled bool `json:"proxy_enabled"`
}

func (h *Handler) loadMediaAccess(ctx context.Context) (mediaAccessSettings, error) {
	if h.st == nil {
		return mediaAccessSettings{}, errors.New("media settings store unavailable")
	}
	raw, err := h.st.GetSetting(ctx, mediaProxySetting)
	if errors.Is(err, sql.ErrNoRows) {
		return mediaAccessSettings{}, nil
	}
	if err != nil {
		return mediaAccessSettings{}, err
	}
	switch raw {
	case "true":
		return mediaAccessSettings{ProxyEnabled: true}, nil
	case "false":
		return mediaAccessSettings{}, nil
	default:
		return mediaAccessSettings{}, errors.New("invalid stored media access setting")
	}
}

func (h *Handler) handleGetMediaAccess(w http.ResponseWriter, r *http.Request) {
	settings, err := h.loadMediaAccess(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media access settings unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (h *Handler) handlePutMediaAccess(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ProxyEnabled *bool `json:"proxy_enabled"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || input.ProxyEnabled == nil || decoder.Decode(new(any)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "proxy_enabled must be a boolean"})
		return
	}
	settings := mediaAccessSettings{ProxyEnabled: *input.ProxyEnabled}
	if h.st == nil || h.st.PutSetting(r.Context(), mediaProxySetting, strconv.FormatBool(settings.ProxyEnabled)) != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "could not save media access settings"})
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (h *Handler) handleMedia(w http.ResponseWriter, r *http.Request) {
	settings, err := h.loadMediaAccess(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media access settings unavailable"})
		return
	}
	h.serveMediaRef(w, r, chi.URLParam(r, "ref"), settings.ProxyEnabled)
}

func (h *Handler) serveMediaRef(w http.ResponseWriter, r *http.Request, refID string, proxyEnabled bool) {
	ref, err := h.st.GetMediaRef(r.Context(), refID)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media ref not found"})
		return
	}
	if err != nil || h.mediaClient == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media unavailable"})
		return
	}
	// The media service chooses the confirmed archive or local file as before.
	// Only signing is subject to this deadline. Downloads use the caller context.
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	signed, err := h.mediaClient.SignMediaURL(ctx, &mediav1.SignMediaURLRequest{Path: ref.Path, TtlSeconds: 300})
	cancel()
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not resolve media"})
		return
	}
	target, err := url.Parse(signed.GetUrl())
	if err != nil || target.Path == "" || target.User != nil || target.Fragment != "" {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid media URL"})
		return
	}
	objectStore := target.Query().Get("X-Amz-Signature") != ""
	if (objectStore && !validHTTPURL(target)) || (!objectStore && target.Path != "/files/"+ref.Path) {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid media URL"})
		return
	}
	if !proxyEnabled {
		location := signed.GetUrl()
		if !objectStore {
			location = h.mediaPublicBaseForRequest(r) + target.RequestURI()
		}
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Media-Delivery", "direct")
		http.Redirect(w, r, location, http.StatusFound)
		return
	}
	service := "object-storage"
	if !objectStore {
		service = "media"
		target = h.internalMediaURL(target.Path, target.RawQuery)
	}
	var contentType string
	switch strings.ToLower(path.Ext(ref.Path)) {
	case ".jpeg", ".jpg":
		contentType = "image/jpeg"
	case ".png":
		contentType = "image/png"
	case ".mp4":
		contentType = "video/mp4"
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unsupported media type"})
		return
	}
	w.Header().Set("X-Media-Delivery", "bff-proxy")
	proxyMediaContent(w, r, target, service, contentType, false)
}

func (h *Handler) handleProxiedLive(w http.ResponseWriter, r *http.Request) {
	format := chi.URLParam(r, "format")
	var contentType string
	switch format {
	case "mp4":
		contentType = "video/mp4"
	case "mjpeg":
		contentType = "multipart/x-mixed-replace"
	case "frame":
		contentType = "image/jpeg"
	default:
		http.NotFound(w, r)
		return
	}
	settings, err := h.loadMediaAccess(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media access settings unavailable"})
		return
	}
	if !settings.ProxyEnabled {
		query := r.URL.Query()
		if query.Get("stream_id") == "" || query.Get("token") == "" {
			http.NotFound(w, r)
			return
		}
		target := url.Values{"stream_id": {query.Get("stream_id")}, "token": {query.Get("token")}}
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Media-Delivery", "direct")
		http.Redirect(w, r, h.mediaPublicBaseForRequest(r)+"/live/"+format+"?"+target.Encode(), http.StatusFound)
		return
	}
	query := url.Values{"stream_id": {r.URL.Query().Get("stream_id")}, "token": {r.URL.Query().Get("token")}}
	target := h.internalMediaURL("/live/"+format, query.Encode())
	proxyMediaContent(w, r, target, "media", contentType, format != "frame")
}

var mediaContentClient = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 15 * time.Second
	transport.DisableCompression = true
	return &http.Client{
		Transport:     transport,
		CheckRedirect: noServiceRedirect,
	}
}()

func proxyMediaContent(w http.ResponseWriter, r *http.Request, target *url.URL, service, contentType string, liveStream bool) {
	unavailable := map[string]string{"error": "upstream media unavailable"}
	if target == nil {
		writeJSON(w, http.StatusBadGateway, unavailable)
		return
	}
	// Destinations come only from the media signer or internal configuration.
	// Build a fresh request so browser credentials and storage-specific headers stay out of it.
	upstream, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target.String(), nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, unavailable)
		return
	}
	for _, name := range []string{"Range", "If-Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
		upstream.Header[name] = r.Header.Values(name)
	}
	response, err := doServiceRequest(mediaContentClient, upstream, service)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, unavailable)
		return
	}
	defer response.Body.Close()

	switch status := response.StatusCode; {
	case status == http.StatusOK || status == http.StatusPartialContent || status == http.StatusNotModified:
	case status >= 400 && status <= 599:
		if status == http.StatusRequestedRangeNotSatisfiable {
			w.Header().Set("Content-Range", response.Header.Get("Content-Range"))
		}
		writeJSON(w, status, unavailable)
		return
	default:
		writeJSON(w, http.StatusBadGateway, unavailable)
		return
	}
	// Use known media types on the application origin. Preserve the upstream
	// boundary for MJPEG and multipart range responses.
	upstreamType, params, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if contentType == "multipart/x-mixed-replace" && upstreamType != contentType {
		writeJSON(w, http.StatusBadGateway, unavailable)
		return
	}
	if contentType == "multipart/x-mixed-replace" || (response.StatusCode == http.StatusPartialContent && upstreamType == "multipart/byteranges") {
		if params["boundary"] == "" {
			writeJSON(w, http.StatusBadGateway, unavailable)
			return
		}
		contentType = mime.FormatMediaType(upstreamType, map[string]string{"boundary": params["boundary"]})
	}
	for _, name := range []string{"Accept-Ranges", "Content-Encoding", "Content-Length", "Content-Range", "ETag", "Last-Modified"} {
		if value := response.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.WriteHeader(response.StatusCode)
	var dst io.Writer = w
	if liveStream {
		controller := http.NewResponseController(w)
		_ = controller.Flush()
		dst = mediaFlushWriter{w, controller}
	}
	if _, err := io.Copy(dst, response.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
}

type mediaFlushWriter struct {
	io.Writer
	controller *http.ResponseController
}

func (w mediaFlushWriter) Write(data []byte) (int, error) {
	n, err := w.Writer.Write(data)
	if err == nil {
		if flushErr := w.controller.Flush(); !errors.Is(flushErr, http.ErrNotSupported) {
			err = flushErr
		}
	}
	return n, err
}
