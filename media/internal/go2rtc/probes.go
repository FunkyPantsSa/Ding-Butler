package go2rtc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	ErrProbeUnavailable    = errors.New("go2rtc probe source is unavailable")
	ErrInvalidProbeOptions = errors.New("invalid Xiaomi probe options")
)

// ProbeOptions distinguishes omitted settings (keep the registered value) from
// explicit empty strings (use the device default). These values are never
// included in diagnostics or errors.
type ProbeOptions struct {
	Channel *string
	Subdid  *string
}

func ProbeSubtypes() []string { return []string{"", "hd", "sd", "auto", "0", "1", "2", "3", "4", "5"} }

func ValidateProbeOptions(options ProbeOptions) error {
	for _, value := range []*string{options.Channel, options.Subdid} {
		if value != nil && (len(*value) > 128 || strings.ContainsAny(*value, "\r\n\x00")) {
			return ErrInvalidProbeOptions
		}
	}
	return nil
}

func validProbeID(id string) bool {
	if !strings.HasPrefix(id, "qp_") || len(id) < 4 || len(id) > 96 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func probeSource(source, subtype string, options ProbeOptions) (string, error) {
	if err := ValidateProbeOptions(options); err != nil {
		return "", err
	}
	valid := false
	for _, candidate := range ProbeSubtypes() {
		if subtype == candidate {
			valid = true
			break
		}
	}
	if !valid {
		return "", ErrInvalidProbeOptions
	}
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "xiaomi" || u.Host == "" {
		return "", ErrInvalidProbeOptions
	}
	q := u.Query()
	if subtype == "" {
		q.Del("subtype")
	} else {
		q.Set("subtype", subtype)
	}
	for key, value := range map[string]*string{"channel": options.Channel, "subdid": options.Subdid} {
		if value == nil {
			continue
		}
		if *value == "" {
			q.Del(key)
		} else {
			q.Set(key, *value)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// FreezeProbeSource captures the registered source once for a whole scan. All
// candidates keep the same model, DID and other query options even if another
// client edits the formal camera while this task runs.
func (m *Manager) FreezeProbeSource(streamID, probeID string) error {
	if !validProbeID(probeID) {
		return ErrInvalidProbeOptions
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	spec, ok := m.streams[streamID]
	if !ok {
		return ErrUnknownStream
	}
	if !m.running || spec.MockMode {
		return ErrProbeUnavailable
	}
	if _, err := probeSource(spec.Source, "", ProbeOptions{}); err != nil {
		return err
	}
	if _, exists := m.probeSpecs[probeID]; exists {
		return ErrInvalidProbeOptions
	}
	if m.probeSpecs == nil {
		m.probeSpecs = make(map[string]StreamSpec)
	}
	spec.StreamID = streamID
	m.probeSpecs[probeID] = spec
	return nil
}

func (m *Manager) ReleaseProbeSource(probeID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.probeSpecs, probeID)
}

// RegisterProbeSource uses PATCH, which only changes go2rtc 1.10.0's runtime
// stream map. PUT persists source URLs and must never be used for probes.
// Temporary names are owned separately from m.streams and cannot replace a
// formal source. Keep the lock across the runtime request to serialize it with
// formal configuration writes and cleanup.
func (m *Manager) RegisterProbeSource(ctx context.Context, streamID, temporaryID, subtype string, options ProbeOptions) error {
	if !validProbeID(temporaryID) {
		return ErrInvalidProbeOptions
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	spec, ok := m.streams[streamID]
	if separator := strings.LastIndexByte(temporaryID, '_'); separator > 0 {
		if frozen, exists := m.probeSpecs[temporaryID[:separator]]; exists {
			if frozen.StreamID != streamID {
				return ErrInvalidProbeOptions
			}
			spec, ok = frozen, true
		}
	}
	if !ok {
		return ErrUnknownStream
	}
	if !m.running || spec.MockMode {
		return ErrProbeUnavailable
	}
	if _, exists := m.streams[temporaryID]; exists {
		return ErrInvalidProbeOptions
	}
	if _, exists := m.probeSources[temporaryID]; exists {
		return ErrInvalidProbeOptions
	}
	source, err := probeSource(spec.Source, subtype, options)
	if err != nil {
		return err
	}
	if m.probeSources == nil {
		m.probeSources = make(map[string]struct{})
	}
	// Record ownership before calling: a lost response may still have created
	// the alias, and the caller must be able to delete it on any error path.
	m.probeSources[temporaryID] = struct{}{}
	return m.probeRequest(ctx, http.MethodPatch, url.Values{"name": {temporaryID}, "src": {source}})
}

// RemoveProbeSource is idempotent and refuses to delete a formal source. The
// 1.10.0 DELETE handler rewrites its startup YAML, so runOnce gives go2rtc a
// disposable runtime configuration. The authoritative config is never touched.
func (m *Manager) RemoveProbeSource(ctx context.Context, temporaryID string) error {
	if !validProbeID(temporaryID) {
		return ErrInvalidProbeOptions
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, formal := m.streams[temporaryID]; formal {
		return ErrInvalidProbeOptions
	}
	if _, exists := m.probeSources[temporaryID]; !exists {
		return nil
	}
	if err := m.probeRequest(ctx, http.MethodDelete, url.Values{"src": {temporaryID}}); err != nil {
		return err
	}
	delete(m.probeSources, temporaryID)
	return nil
}

func (m *Manager) probeRequest(ctx context.Context, method string, query url.Values) error {
	req, err := http.NewRequestWithContext(ctx, method, m.APIBaseURL()+"/api/streams?"+query.Encode(), nil)
	if err != nil {
		return ErrProbeUnavailable
	}
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return ErrProbeUnavailable
	}
	defer resp.Body.Close()
	if method == http.MethodDelete && resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ErrProbeUnavailable
	}
	return nil
}

// ProbeRTSPURL constructs only a local relay URL and does not consult or mutate
// the formal source map. The consumer must open this URL to trigger pull.
func (m *Manager) ProbeRTSPURL(temporaryID string) string {
	if !validProbeID(temporaryID) {
		return ""
	}
	addr := m.rtspAddr
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	return (&url.URL{Scheme: "rtsp", Host: addr, Path: "/" + temporaryID}).String()
}

// ProbeSnapshot contains no URL, credentials, DID, raw SDP or remote address.
// ProducerID includes the process generation so a go2rtc restart invalidates a
// sample even when the restarted process reuses numeric connection IDs.
type ProbeSnapshot struct {
	ProducerID    string
	BytesReceived int64
	AudioTracks   []string
}

func (m *Manager) ProbeSnapshot(ctx context.Context, temporaryID string) (ProbeSnapshot, error) {
	if !validProbeID(temporaryID) {
		return ProbeSnapshot{}, ErrInvalidProbeOptions
	}
	m.mu.RLock()
	_, owned := m.probeSources[temporaryID]
	generation, running := m.processGeneration, m.running
	m.mu.RUnlock()
	if !owned || !running {
		return ProbeSnapshot{}, ErrProbeUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.APIBaseURL()+"/api/streams?src="+url.QueryEscape(temporaryID), nil)
	if err != nil {
		return ProbeSnapshot{}, ErrProbeUnavailable
	}
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return ProbeSnapshot{}, ErrProbeUnavailable
	}
	defer resp.Body.Close()
	var raw struct {
		Producers []struct {
			ID        json.Number `json:"id"`
			Bytes     *int64      `json:"bytes_recv"`
			Receivers []struct {
				Codec struct {
					Name     string `json:"codec_name"`
					Rate     int    `json:"clock_rate"`
					Channels int    `json:"channels"`
				} `json:"codec"`
			} `json:"receivers"`
		} `json:"producers"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, (256<<10)+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(body) > 256<<10 || json.Unmarshal(body, &raw) != nil || len(raw.Producers) != 1 {
		return ProbeSnapshot{}, ErrProbeUnavailable
	}
	p := raw.Producers[0]
	id, err := strconv.ParseUint(string(p.ID), 10, 32)
	if err != nil || id == 0 || p.Bytes == nil || *p.Bytes < 0 {
		return ProbeSnapshot{}, ErrProbeUnavailable
	}
	m.mu.RLock()
	stillCurrent := generation == m.processGeneration && m.running
	m.mu.RUnlock()
	if !stillCurrent {
		return ProbeSnapshot{}, ErrProbeUnavailable
	}
	out := ProbeSnapshot{ProducerID: fmt.Sprintf("%d:%d", generation, id), BytesReceived: *p.Bytes, AudioTracks: []string{}}
	seen := map[string]bool{}
	for _, receiver := range p.Receivers {
		c := receiver.Codec
		if c.Channels <= 0 && c.Rate == 90000 {
			continue
		}
		name := safeAudioCodec(c.Name)
		if name != "" && !seen[name] {
			out.AudioTracks = append(out.AudioTracks, name)
			seen[name] = true
		}
	}
	sort.Strings(out.AudioTracks)
	return out, nil
}

func safeAudioCodec(name string) string {
	switch strings.ToUpper(name) {
	case "AAC", "PCMA", "PCMU", "OPUS", "PCM", "PCML", "L16", "MP3", "G711", "G726", "FLAC":
		return strings.ToUpper(name)
	default:
		return ""
	}
}

// ReceiveBitrate returns the total producer receive rate, including audio and
// transport overhead. A restart, reset or invalid window has no usable sample.
func ReceiveBitrate(start, end ProbeSnapshot, elapsed time.Duration) *float64 {
	if elapsed <= 0 || start.ProducerID == "" || start.ProducerID != end.ProducerID || start.BytesReceived < 0 || end.BytesReceived < start.BytesReceived {
		return nil
	}
	rate := float64(end.BytesReceived-start.BytesReceived) * 8 / elapsed.Seconds()
	if math.IsNaN(rate) || math.IsInf(rate, 0) {
		return nil
	}
	return &rate
}
