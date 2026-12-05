package signer

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Signer struct {
	mediaSecret []byte
	liveSecret  []byte
}

func New(mediaSecret, liveSecret string) *Signer {
	return &Signer{
		mediaSecret: []byte(mediaSecret),
		liveSecret:  []byte(liveSecret),
	}
}

// SignPath creates a signed relative URL query for a media file path.
func (s *Signer) SignPath(relPath string, ttlSeconds int64) (string, int64) {
	if ttlSeconds <= 0 {
		ttlSeconds = 300
	}
	clean := strings.TrimPrefix(relPath, "/")
	exp := time.Now().Add(time.Duration(ttlSeconds) * time.Second).UnixMilli()
	sig := s.compute(s.mediaSecret, fmt.Sprintf("%s:%d", clean, exp))
	q := url.Values{}
	q.Set("expires", strconv.FormatInt(exp, 10))
	q.Set("sig", sig)
	return fmt.Sprintf("/files/%s?%s", clean, q.Encode()), exp
}

// VerifyPath validates HMAC signature and expiry for /files/{relPath}.
func (s *Signer) VerifyPath(relPath, expiresStr, sig string) bool {
	if len(s.mediaSecret) == 0 {
		return false
	}
	exp, err := strconv.ParseInt(expiresStr, 10, 64)
	if err != nil || time.Now().UnixMilli() > exp {
		return false
	}
	clean := strings.TrimPrefix(relPath, "/")
	expected := s.compute(s.mediaSecret, fmt.Sprintf("%s:%d", clean, exp))
	return hmac.Equal([]byte(sig), []byte(expected))
}

// IssueLiveToken creates a short-lived HMAC token for WebRTC / live stream access.
func (s *Signer) IssueLiveToken(streamID string, ttlSeconds int64) (string, int64) {
	if ttlSeconds <= 0 {
		ttlSeconds = 60
	}
	exp := time.Now().Add(time.Duration(ttlSeconds) * time.Second).UnixMilli()
	sig := s.compute(s.liveSecret, fmt.Sprintf("live:%s:%d", streamID, exp))
	return fmt.Sprintf("%d.%s", exp, sig), exp
}

// VerifyLiveToken checks a live token for streamID.
func (s *Signer) VerifyLiveToken(streamID, token string) bool {
	_, ok := s.LiveTokenExpiry(streamID, token)
	return ok
}

// LiveTokenExpiry returns the authenticated expiry for bounding an open HTTP
// stream as well as its initial handshake.
func (s *Signer) LiveTokenExpiry(streamID, token string) (time.Time, bool) {
	if len(s.liveSecret) == 0 || streamID == "" {
		return time.Time{}, false
	}
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return time.Time{}, false
	}
	exp, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || time.Now().UnixMilli() > exp {
		return time.Time{}, false
	}
	expected := s.compute(s.liveSecret, fmt.Sprintf("live:%s:%d", streamID, exp))
	if !hmac.Equal([]byte(parts[1]), []byte(expected)) {
		return time.Time{}, false
	}
	return time.UnixMilli(exp), true
}

func (s *Signer) compute(secret []byte, msg string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}
