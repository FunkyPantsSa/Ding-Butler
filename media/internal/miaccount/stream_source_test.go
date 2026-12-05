package miaccount

import (
	"path/filepath"
	"testing"
)

func TestSourceQualityChangeBypassesCachedXiaomiURL(t *testing.T) {
	m := NewManager(filepath.Join(t.TempDir(), "creds.json"))
	if err := m.SaveCreds(Creds{UserID: "test-user", PassToken: "test-pass"}); err != nil {
		t.Fatal(err)
	}
	const low = "xiaomi://test-user:cn@192.0.2.1?did=123&model=test&subtype=2"
	const high = "xiaomi://test-user:cn@192.0.2.1?did=123&model=test&subtype=hd"
	if got, mock := m.ResolveStreamURL("123", low); got != low || mock {
		t.Fatalf("initial source not resolved")
	}
	if got, mock := m.ResolveStreamURL("123", high); got != high || mock {
		t.Fatal("quality update reused the old five-minute source cache")
	}
	if got, _ := m.ResolveStreamURL("123", ""); got != high {
		t.Fatal("cache did not retain the latest selected source")
	}
}
