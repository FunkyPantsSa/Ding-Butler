package stream

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/diagnostics"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRPCLogKeepsFailureContextWithoutUpstreamMessage(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	logStreamRPC("media.EnsureStream", "cam1", "sess1", time.Now(), status.Error(codes.Unavailable, "rtsp://test-private-user:test-private-password@camera/live?token=test-private-token"))
	for _, field := range []string{"media.EnsureStream", `stream_id="cam1"`, `session_id="sess1"`, "code=Unavailable", "elapsed_ms="} {
		if !strings.Contains(output.String(), field) {
			t.Errorf("missing %s in log %s", field, output.String())
		}
	}
	for _, secret := range []string{"test-private-user", "test-private-password", "test-private-token", "rtsp://"} {
		if strings.Contains(output.String(), secret) {
			t.Errorf("RPC log exposes upstream detail: %s", output.String())
		}
	}
}

func TestProbeFailureLogsAreSafeLimitedAndRecover(t *testing.T) {
	var output bytes.Buffer
	m := NewManager(nil, nil, nil, nil)
	m.failures = diagnostics.NewFailureLog(log.New(&output, "", 0))
	secretErr := errors.New("redis://test-user:test-password@host/0?token=test-secret")

	m.logProbe("lease_probe", "camera\nforged", secretErr)
	m.logProbe("lease_probe", "cam1", secretErr)
	m.logProbe("lease_probe", "cam1", nil)

	logs := output.String()
	if got := strings.Count(logs, "status=failed"); got != 1 {
		t.Fatalf("failed log count=%d, want 1: %s", got, logs)
	}
	if !strings.Contains(logs, `stream_id="<redacted>"`) || !strings.Contains(logs, "reason=") || !strings.Contains(logs, "status=recovered failures=2") {
		t.Fatalf("expected safe failure and recovery fields: %s", logs)
	}
	for _, secret := range []string{"password", "token=test-secret", "redis://", "forged"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("probe log exposes %q: %s", secret, logs)
		}
	}
}
