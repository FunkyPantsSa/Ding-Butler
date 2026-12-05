package signer

import (
	"net/url"
	"testing"
)

func TestSignAndVerifyPath(t *testing.T) {
	s := New("media-secret", "live-secret")
	signed, exp := s.SignPath("snapshots/cam1/test.jpg", 60)
	if exp <= 0 {
		t.Fatalf("expected positive exp, got %d", exp)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	q := u.Query()
	if !s.VerifyPath("snapshots/cam1/test.jpg", q.Get("expires"), q.Get("sig")) {
		t.Fatal("expected signature to verify")
	}
	if s.VerifyPath("snapshots/cam1/other.jpg", q.Get("expires"), q.Get("sig")) {
		t.Fatal("expected tampered path to fail")
	}
	if s.VerifyPath("snapshots/cam1/test.jpg", "1000", q.Get("sig")) {
		t.Fatal("expected expired timestamp to fail")
	}
}

func TestLiveToken(t *testing.T) {
	s := New("media-secret", "live-secret")
	tok, _ := s.IssueLiveToken("cam1", 60)
	if !s.VerifyLiveToken("cam1", tok) {
		t.Fatal("expected valid live token")
	}
	if s.VerifyLiveToken("cam2", tok) {
		t.Fatal("expected wrong stream_id to fail")
	}
}

func TestUnconfiguredSignerCannotAuthorizeMedia(t *testing.T) {
	s := New("", "")
	token, _ := s.IssueLiveToken("cam1", 60)
	if s.VerifyLiveToken("cam1", token) {
		t.Fatal("empty live secret accepted a forged token")
	}
	signed, _ := s.SignPath("snapshots/cam1/image.jpg", 60)
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	if s.VerifyPath("snapshots/cam1/image.jpg", u.Query().Get("expires"), u.Query().Get("sig")) {
		t.Fatal("empty media secret accepted a forged file signature")
	}
}
