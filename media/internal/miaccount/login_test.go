package miaccount

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type loginRoundTripFunc func(*http.Request) (*http.Response, error)

func (f loginRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestSilentLoginDoesNotSucceedWhenSavingCredentialsFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.json")
	m := NewManager(path)
	if err := m.SaveCreds(Creds{UserID: "123", ServiceToken: "test-service-token", PassToken: "test-pass-token"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	previousTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	requests := 0
	http.DefaultTransport = loginRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.URL.Host != "account.xiaomi.com" || r.URL.Path != "/pass/serviceLogin" {
			t.Fatalf("unexpected login request: %s", r.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"code":0,"ssecurity":"test-refreshed-security","userId":123}`)),
			Request:    r,
		}, nil
	})
	state, err := m.StartLogin("123", "test-password", false)
	if err == nil || state.Status != "error" || state.UserID != "" {
		t.Fatalf("failed credential save reported successful login: state=%+v err=%v", state, err)
	}
	if requests != 1 {
		t.Fatalf("silent login made %d requests, want 1", requests)
	}
}
