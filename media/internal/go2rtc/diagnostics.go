package go2rtc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var ErrUnknownStream = errors.New("stream is not registered")

type DiagnosticTrack struct {
	Kind      string `json:"kind"`
	Codec     string `json:"codec"`
	ClockRate int    `json:"clock_rate,omitempty"`
	Channels  int    `json:"channels,omitempty"`
}

type StreamDiagnostics struct {
	StreamID      string            `json:"stream_id"`
	SourceType    string            `json:"source_type"`
	Source        string            `json:"source"`
	Model         string            `json:"model,omitempty"`
	Subtype       string            `json:"subtype"`
	Running       bool              `json:"running"`
	MockMode      bool              `json:"mock_mode"`
	Producers     int               `json:"producers"`
	Consumers     int               `json:"consumers"`
	SourceTracks  []DiagnosticTrack `json:"source_tracks"`
	OutputTracks  []DiagnosticTrack `json:"output_tracks"`
	ReceivedBytes int64             `json:"received_bytes"`
	SentBytes     int64             `json:"sent_bytes"`
	Warnings      []string          `json:"warnings"`
}

// Diagnostics returns a strict allowlist of go2rtc metadata. The original API
// includes complete camera URLs and credentials and must never be proxied.
func (m *Manager) Diagnostics(ctx context.Context, streamID string) (StreamDiagnostics, error) {
	m.mu.RLock()
	spec, ok := m.streams[streamID]
	running := m.running
	m.mu.RUnlock()
	if !ok {
		return StreamDiagnostics{}, ErrUnknownStream
	}
	d := StreamDiagnostics{StreamID: streamID, Running: running, MockMode: spec.MockMode, SourceTracks: []DiagnosticTrack{}, OutputTracks: []DiagnosticTrack{}, Warnings: []string{}}
	u, err := url.Parse(spec.Source)
	if err == nil && u.Scheme != "" {
		d.SourceType = strings.ToLower(u.Scheme)
		d.Source = d.SourceType + "://" + u.Host
		if d.SourceType == "xiaomi" {
			d.Model = u.Query().Get("model")
			d.Subtype = u.Query().Get("subtype")
		}
	} else {
		d.SourceType, d.Source = "file", "本地视频文件（路径已隐藏）"
	}
	if !running || spec.MockMode {
		d.Warnings = append(d.Warnings, "go2rtc 未运行或当前为演示流，未获取真实媒体参数。")
		return d, nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, m.APIBaseURL()+"/api/streams?src="+url.QueryEscape(streamID), nil)
	if err != nil {
		return d, err
	}
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		d.Warnings = append(d.Warnings, "go2rtc 诊断接口暂不可用。")
		return d, nil
	}
	defer response.Body.Close()
	var raw struct {
		Producers []struct {
			Bytes     int64 `json:"bytes_recv"`
			Receivers []struct {
				Codec struct {
					Name      string `json:"codec_name"`
					ClockRate int    `json:"clock_rate"`
					Channels  int    `json:"channels"`
				} `json:"codec"`
			} `json:"receivers"`
		} `json:"producers"`
		Consumers []struct {
			Bytes   int64 `json:"bytes_send"`
			Senders []struct {
				Codec struct {
					Name      string `json:"codec_name"`
					ClockRate int    `json:"clock_rate"`
					Channels  int    `json:"channels"`
				} `json:"codec"`
			} `json:"senders"`
		} `json:"consumers"`
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (256<<10)+1))
	if response.StatusCode != http.StatusOK || err != nil || len(body) > 256<<10 || json.Unmarshal(body, &raw) != nil {
		d.Warnings = append(d.Warnings, "go2rtc 尚未提供有效的流参数，请等待拉流完成后刷新。")
		return d, nil
	}
	d.Producers, d.Consumers = len(raw.Producers), len(raw.Consumers)
	appendTrack := func(tracks []DiagnosticTrack, name string, rate, channels int) []DiagnosticTrack {
		kind := "video"
		if channels > 0 || rate != 90000 {
			kind = "audio"
		}
		track := DiagnosticTrack{Kind: kind, Codec: name, ClockRate: rate, Channels: channels}
		for _, old := range tracks {
			if old == track {
				return tracks
			}
		}
		return append(tracks, track)
	}
	for _, producer := range raw.Producers {
		d.ReceivedBytes += producer.Bytes
		for _, receiver := range producer.Receivers {
			c := receiver.Codec
			d.SourceTracks = appendTrack(d.SourceTracks, c.Name, c.ClockRate, c.Channels)
		}
	}
	for _, consumer := range raw.Consumers {
		d.SentBytes += consumer.Bytes
		for _, sender := range consumer.Senders {
			c := sender.Codec
			d.OutputTracks = appendTrack(d.OutputTracks, c.Name, c.ClockRate, c.Channels)
		}
	}
	return d, nil
}
