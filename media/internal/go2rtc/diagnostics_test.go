package go2rtc

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiagnosticsAllowlistDoesNotExposeCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/streams" || r.URL.Query().Get("src") != "mi_cam" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"producers":[{"url":"xiaomi://test-private-user:test-private-password@192.0.2.1?token=test-private-token","bytes_recv":4096,"receivers":[{"codec":{"codec_name":"H265","clock_rate":90000}}]}],"consumers":[{"url":"secret-consumer","bytes_send":2048,"senders":[{"codec":{"codec_name":"H265","clock_rate":90000}},{"codec":{"codec_name":"AAC","clock_rate":16000,"channels":1}}]}]}`))
	}))
	defer server.Close()
	m := NewManager("", strings.TrimPrefix(server.URL, "http://"), ":8554", ":8555", filepath.Join(t.TempDir(), "go2rtc.yaml"), true)
	m.streams["mi_cam"] = StreamSpec{StreamID: "mi_cam", Source: "xiaomi://test-private-user:test-private-password@192.0.2.1?did=private-did&model=chuangmi.camera.test&subtype=2&token=test-private-token"}
	m.running = true
	d, err := m.Diagnostics(context.Background(), "mi_cam")
	if err != nil {
		t.Fatal(err)
	}
	if d.Subtype != "2" || d.Model != "chuangmi.camera.test" || d.ReceivedBytes != 4096 || d.SentBytes != 2048 || len(d.SourceTracks) != 1 || len(d.OutputTracks) != 2 {
		t.Fatalf("wrong metadata: %+v", d)
	}
	raw, _ := json.Marshal(d)
	if strings.Contains(string(raw), "private-") || strings.Contains(string(raw), "secret-consumer") {
		t.Fatal("diagnostics exposed credentials or raw go2rtc metadata")
	}
	if _, err := m.Diagnostics(context.Background(), "unknown"); !errors.Is(err, ErrUnknownStream) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestSourceChangesAreAppliedSynchronouslyAndFailuresPreserveRuntimeState(t *testing.T) {
	var received []string
	var methods []string
	putStatuses := []int{http.StatusOK, http.StatusOK, http.StatusBadGateway, http.StatusOK}
	putCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		if r.Method == http.MethodDelete {
			if r.URL.Query().Get("src") != "cam1" {
				t.Errorf("unexpected delete request: %s", r.URL)
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		received = append(received, r.URL.Query().Get("src"))
		status := putStatuses[putCount]
		putCount++
		w.WriteHeader(status)
	}))
	defer server.Close()
	m := NewManager("", strings.TrimPrefix(server.URL, "http://"), ":8554", ":8555", filepath.Join(t.TempDir(), "go2rtc.yaml"), true)
	m.running = true
	const low = "xiaomi://test-user:cn@192.0.2.1?model=test&subtype=sd"
	const high = "xiaomi://test-user:cn@192.0.2.1?model=test&subtype=hd"
	first, err := m.UpsertStream("cam1", low)
	if err != nil || first.SourceChanged {
		t.Fatalf("first=%+v %v", first, err)
	}
	changed, err := m.UpsertStream("cam1", high)
	wantHigh := preferTCPForXiaomi(high)
	if err != nil || !changed.SourceChanged || len(received) != 2 || received[1] != wantHigh || strings.Join(methods, ",") != "PUT,DELETE,PUT" {
		t.Fatalf("changed=%+v methods=%v received=%v err=%v", changed, methods, received, err)
	}
	if _, err = m.UpsertStream("cam1", low); err == nil {
		t.Fatal("failed reload reported success")
	}
	if m.streams["cam1"].Source != wantHigh || putCount != 4 || received[3] != wantHigh {
		t.Fatal("failed reload replaced the runtime source diagnostic")
	}
}
