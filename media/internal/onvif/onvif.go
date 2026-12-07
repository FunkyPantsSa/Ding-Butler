package onvif

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

var profileTokenRe = regexp.MustCompile(`token="([^"]+)"`)

type Client struct {
	baseURL      string
	httpClient   *http.Client
	mockFallback bool
	mu           sync.Mutex
	mockPan      map[string]float64
	mockTilt     map[string]float64
}

func NewClient(baseURL string, mockFallback bool) *Client {
	return &Client{
		baseURL:      strings.TrimRight(baseURL, "/"),
		httpClient:   &http.Client{Timeout: 5 * time.Second},
		mockFallback: mockFallback,
		mockPan:      make(map[string]float64),
		mockTilt:     make(map[string]float64),
	}
}

func (c *Client) Move(ctx context.Context, streamID, command string, presetID int32, durationSec, speed float64) (bool, string) {
	if durationSec <= 0 {
		durationSec = 0.8
	}
	if speed <= 0 {
		speed = 0.5
	}
	cmd := strings.ToLower(strings.TrimSpace(command))

	// Try real ONVIF SOAP first if configured.
	if c.baseURL != "" {
		if ok, msg, err := c.moveSOAP(ctx, cmd, presetID, durationSec, speed); err == nil {
			return ok, msg
		} else if !c.mockFallback {
			return false, err.Error()
		}
	}

	// Mock fallback when physical ONVIF bridge is not running.
	c.mu.Lock()
	defer c.mu.Unlock()
	switch cmd {
	case "left":
		c.mockPan[streamID] -= speed * durationSec
	case "right":
		c.mockPan[streamID] += speed * durationSec
	case "up":
		c.mockTilt[streamID] += speed * durationSec
	case "down":
		c.mockTilt[streamID] -= speed * durationSec
	case "home":
		c.mockPan[streamID] = 0
		c.mockTilt[streamID] = 0
	case "preset":
		c.mockPan[streamID] = float64(presetID) * 0.25
		c.mockTilt[streamID] = 0
	case "set_preset":
		return true, fmt.Sprintf("mock set_preset %d ok (pan=%.2f, tilt=%.2f)", presetID, c.mockPan[streamID], c.mockTilt[streamID])
	case "stop":
	default:
		return false, fmt.Sprintf("unsupported ptz command: %s", command)
	}
	return true, fmt.Sprintf("mock PTZ %s ok (pan=%.2f, tilt=%.2f)", cmd, c.mockPan[streamID], c.mockTilt[streamID])
}

func (c *Client) Position(streamID string) (float64, float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mockPan[streamID], c.mockTilt[streamID]
}

func (c *Client) moveSOAP(ctx context.Context, cmd string, presetID int32, durationSec, speed float64) (bool, string, error) {
	tok, err := c.getProfileToken(ctx)
	if err != nil {
		return false, "", err
	}
	return c.moveWithProfile(ctx, tok, cmd, presetID, durationSec, speed)
}

func (c *Client) moveWithProfile(ctx context.Context, tok, cmd string, presetID int32, durationSec, speed float64) (bool, string, error) {
	var escaped bytes.Buffer
	if err := xml.EscapeText(&escaped, []byte(tok)); err != nil {
		return false, "", err
	}
	tok = escaped.String()
	if cmd == "stop" {
		if err := c.stop(ctx, tok); err != nil {
			return false, "", err
		}
		return true, "onvif stop ok", nil
	}
	if cmd == "set_preset" {
		body := fmt.Sprintf(`<SetPreset xmlns="http://www.onvif.org/ver20/ptz/wsdl"><ProfileToken>%s</ProfileToken><PresetToken>%d</PresetToken></SetPreset>`, tok, presetID)
		if _, err := c.soap(ctx, "/onvif/ptz_service", body, "http://www.onvif.org/ver20/ptz/wsdl/SetPreset"); err != nil {
			return false, "", err
		}
		return true, fmt.Sprintf("onvif set_preset %d ok", presetID), nil
	}
	if cmd == "preset" || cmd == "home" {
		pid := presetID
		if cmd == "home" && pid == 0 {
			pid = 1
		}
		body := fmt.Sprintf(`<GotoPreset xmlns="http://www.onvif.org/ver20/ptz/wsdl"><ProfileToken>%s</ProfileToken><PresetToken>%d</PresetToken></GotoPreset>`, tok, pid)
		if _, err := c.soap(ctx, "/onvif/ptz_service", body, "http://www.onvif.org/ver20/ptz/wsdl/GotoPreset"); err != nil {
			return false, "", err
		}
		return true, fmt.Sprintf("onvif preset %d ok", pid), nil
	}

	var dx, dy float64
	switch cmd {
	case "left":
		dx = -speed
	case "right":
		dx = speed
	case "up":
		dy = speed
	case "down":
		dy = -speed
	default:
		return false, fmt.Sprintf("unknown command %s", cmd), nil
	}

	body := fmt.Sprintf(
		`<ContinuousMove xmlns="http://www.onvif.org/ver20/ptz/wsdl"><ProfileToken>%s</ProfileToken><Velocity><PanTilt x="%.3f" y="%.3f" xmlns="http://www.onvif.org/ver10/schema"/></Velocity></ContinuousMove>`,
		tok, dx, dy,
	)
	if _, err := c.soap(ctx, "/onvif/ptz_service", body, "http://www.onvif.org/ver20/ptz/wsdl/ContinuousMove"); err != nil {
		return false, "", err
	}
	timer := time.NewTimer(time.Duration(durationSec * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	_ = c.stop(context.Background(), tok)
	return true, fmt.Sprintf("onvif move %s ok", cmd), nil
}

func (c *Client) getProfileToken(ctx context.Context) (string, error) {
	resp, err := c.soap(
		ctx,
		"/onvif/media_service",
		`<GetProfiles xmlns="http://www.onvif.org/ver20/media/wsdl"/>`,
		"http://www.onvif.org/ver20/media/wsdl/GetProfiles",
	)
	if err != nil {
		return "", err
	}
	m := profileTokenRe.FindStringSubmatch(resp)
	if len(m) < 2 {
		return "Profile_1", nil
	}
	return m[1], nil
}

func (c *Client) stop(ctx context.Context, tok string) error {
	body := fmt.Sprintf(`<Stop xmlns="http://www.onvif.org/ver20/ptz/wsdl"><ProfileToken>%s</ProfileToken><PanTilt>true</PanTilt><Zoom>false</Zoom></Stop>`, tok)
	_, err := c.soap(ctx, "/onvif/ptz_service", body, "http://www.onvif.org/ver20/ptz/wsdl/Stop")
	return err
}

func (c *Client) soap(ctx context.Context, service, body, action string) (string, error) {
	env := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body>%s</s:Body></s:Envelope>`, body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+service, bytes.NewBufferString(env))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", fmt.Sprintf(`application/soap+xml; charset=utf-8; action="%s"`, action))
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("onvif status %d", resp.StatusCode)
	}
	const maxResponse = 256 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return "", fmt.Errorf("invalid ONVIF response body")
	}
	var envelope struct {
		Fault *struct{} `xml:"Body>Fault"`
	}
	if xml.Unmarshal(raw, &envelope) == nil && envelope.Fault != nil {
		return "", fmt.Errorf("ONVIF command rejected")
	}
	return string(raw), nil
}
