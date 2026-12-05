package diagnostics

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"
)

func TestFailureLogBoundsRepeatsAndReportsRecovery(t *testing.T) {
	var output bytes.Buffer
	logger := log.New(&output, "", 0)
	failures := NewFailureLog(logger)
	failures.repeatAfter = time.Hour
	fields := `[stream] operation=probe stream_id="cam1"`

	failures.Failed("probe", fields, "connection failed")
	failures.Failed("probe", fields, "connection failed")
	failures.Recovered("probe", fields)

	logs := output.String()
	if got := strings.Count(logs, "status=failed"); got != 1 {
		t.Fatalf("failed log count=%d, want 1: %s", got, logs)
	}
	if !strings.Contains(logs, "status=recovered failures=2") || !strings.Contains(logs, "outage_ms=") {
		t.Fatalf("recovery summary missing: %s", logs)
	}
}
