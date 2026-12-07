package patrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

type Fence struct {
	RunID   string `json:"run_id"`
	Epoch   int64  `json:"epoch"`
	Ordinal int    `json:"ordinal"`
}

type Presets struct {
	Provider, Binding, Revision, Reason string
	CanGoto                             bool
	Positions                           map[string]string
}

type PresetAction struct {
	Command, Token, Revision, Binding string
}

type PresetClient func(context.Context, store.Stream, PresetAction, *Fence) (Presets, error)

type Transport struct {
	Presets       PresetClient
	MediaBase     string
	MediaToken    string
	AnalyzerBase  string
	AnalyzerToken string
}

type requestError struct {
	Status int
}

func (e requestError) Error() string { return http.StatusText(e.Status) }

var client = &http.Client{
	Timeout:       45 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func request(ctx context.Context, method, base, token, resource string, query url.Values, payload any, size int64) ([]byte, error) {
	target, err := url.Parse(base)
	if err != nil || target.Hostname() == "" || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") || token == "" {
		return nil, errors.New("invalid patrol service configuration")
	}
	target.Path = strings.TrimRight(target.Path, "/") + resource
	target.RawPath, target.RawQuery, target.Fragment = "", query.Encode(), ""
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, requestError{Status: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, size+1))
	if err != nil || int64(len(data)) > size {
		return nil, errors.New("invalid patrol service response size")
	}
	return data, nil
}

type frameRequest struct {
	StreamID   string             `json:"stream_id"`
	SourceHash string             `json:"source_hash"`
	Fence      Fence              `json:"patrol"`
	Started    int64              `json:"started_at,omitempty"`
	Save       *store.PatrolFrame `json:"save,omitempty"`
	Metadata   *store.PatrolPoint `json:"metadata,omitempty"`
}

func (t Transport) frames(ctx context.Context, r store.PatrolRun, ordinal int) ([]store.PatrolFrame, error) {
	data, err := request(ctx, http.MethodPost, t.MediaBase, t.MediaToken, "/streams/patrol-frames", nil,
		frameRequest{StreamID: r.StreamID, SourceHash: r.Plan.SourceHash, Fence: Fence{r.ID, r.Epoch, ordinal}}, 34<<20)
	var frames []store.PatrolFrame
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(data, &frames)
	return frames, err
}

func (t Transport) save(ctx context.Context, r store.PatrolRun, p store.PatrolPoint, image store.PatrolFrame) error {
	_, err := request(ctx, http.MethodPost, t.MediaBase, t.MediaToken, "/streams/patrol-frames", nil, frameRequest{
		StreamID: r.StreamID, SourceHash: r.Plan.SourceHash, Fence: Fence{r.ID, r.Epoch, p.Ordinal},
		Started: r.CreatedAt, Save: &image, Metadata: &p,
	}, 0)
	return err
}

func (t Transport) image(ctx context.Context, streamID, ref string) ([]byte, error) {
	return request(ctx, http.MethodGet, t.MediaBase, t.MediaToken, "/streams/patrol-image",
		url.Values{"stream_id": {streamID}, "ref": {ref}}, nil, 8<<20)
}

type compareRequest struct {
	Mode    string      `json:"mode"`
	Before  []byte      `json:"before,omitempty"`
	After   []byte      `json:"after,omitempty"`
	Samples [][]byte    `json:"samples,omitempty"`
	Region  *store.BBox `json:"region,omitempty"`
}

func (t Transport) compare(ctx context.Context, requestBody compareRequest) (store.PatrolComparison, error) {
	var out store.PatrolComparison
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		data, err := request(ctx, http.MethodPost, t.AnalyzerBase, t.AnalyzerToken, "/patrol/compare", nil, requestBody, 32768)
		if errors.Is(err, requestError{Status: http.StatusTooManyRequests}) {
			if !sleep(ctx, 250*time.Millisecond) {
				return out, ctx.Err()
			}
			continue
		}
		if errors.Is(err, requestError{Status: http.StatusUnprocessableEntity}) {
			return store.PatrolComparison{Status: "unclear", Reason: "invalid_image"}, nil
		}
		if err != nil {
			return out, err
		}
		err = json.Unmarshal(data, &out)
		return out, err
	}
}

func (t Transport) review(ctx context.Context, before, after []byte, p store.PatrolComparison, question string) (store.PatrolModel, error) {
	var out store.PatrolModel
	data, err := request(ctx, http.MethodPost, t.AnalyzerBase, t.AnalyzerToken, "/patrol/review", nil, struct {
		Before        []byte       `json:"before"`
		After         []byte       `json:"after"`
		Boxes         []store.BBox `json:"boxes"`
		PreviousBoxes []store.BBox `json:"previous_boxes"`
		Question      string       `json:"question"`
	}{before, after, p.Boxes, p.PreviousBoxes, question}, 8192)
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	return out, err
}
