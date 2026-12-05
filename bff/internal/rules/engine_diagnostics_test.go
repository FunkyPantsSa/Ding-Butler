package rules

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/diagnostics"
)

func TestRedisFailureDiagnosticsAreBoundedAndDoNotExposeErrorText(t *testing.T) {
	var output bytes.Buffer
	engine := NewDefaultEngine(nil)
	engine.failures = diagnostics.NewFailureLog(log.New(&output, "", 0))
	secretErr := errors.New("redis://test-user:test-password@host/0?token=test-secret")

	engine.logRedisResult(context.Background(), "window_count", "cam1", secretErr)
	engine.logRedisResult(context.Background(), "window_count", "cam1", secretErr)
	engine.logRedisResult(context.Background(), "window_count", "cam1", nil)

	logs := output.String()
	if got := strings.Count(logs, "status=failed"); got != 1 {
		t.Fatalf("failed log count=%d, want 1: %s", got, logs)
	}
	if !strings.Contains(logs, "operation=window_count") || !strings.Contains(logs, "status=recovered failures=2") {
		t.Fatalf("operation or recovery context missing: %s", logs)
	}
	for _, secret := range []string{"password", "token=test-secret", "redis://"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("rule diagnostics expose %q: %s", secret, logs)
		}
	}
}
