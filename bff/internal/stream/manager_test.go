package stream

import (
	"context"
	"encoding/json"
	"testing"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	commonv1 "github.com/ding-butler/mi-butler/api/gen/go/common/v1"
	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/miniredis"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

type mediaMock struct {
	mediav1.MediaServiceClient
	ensured int
}

func (m *mediaMock) EnsureStream(_ context.Context, _ *mediav1.EnsureStreamRequest, _ ...grpc.CallOption) (*mediav1.StreamInfo, error) {
	m.ensured++
	return &mediav1.StreamInfo{InternalRtspUrl: "mock://cam1"}, nil
}

func (m *mediaMock) Health(context.Context, *commonv1.Empty, ...grpc.CallOption) (*commonv1.HealthAck, error) {
	return &commonv1.HealthAck{}, nil
}

type analyzerMock struct {
	analyzerv1.AnalyzerServiceClient
	opened  int
	request *analyzerv1.OpenSessionRequest
	options []grpc.CallOption
}

func (m *analyzerMock) OpenSession(_ context.Context, req *analyzerv1.OpenSessionRequest, opts ...grpc.CallOption) (*analyzerv1.SessionAck, error) {
	m.opened++
	m.request = req
	m.options = opts
	return &analyzerv1.SessionAck{}, nil
}

func (m *analyzerMock) Heartbeat(_ context.Context, req *analyzerv1.HeartbeatRequest, _ ...grpc.CallOption) (*analyzerv1.HeartbeatAck, error) {
	return &analyzerv1.HeartbeatAck{SessionId: req.SessionId, Status: "running"}, nil
}

func TestExplicitEmptyDetectorSelectionIsPreserved(t *testing.T) {
	s, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.PutSetting(ctx, "notifications", `{"enabled_detectors":[]}`); err != nil {
		t.Fatal(err)
	}
	a := &analyzerMock{}
	m := NewManager(s, nil, nil, a)
	st, _ := s.GetStream(ctx, "cam1")
	if err := m.StartAnalysis(ctx, *st); err != nil {
		t.Fatal(err)
	}
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(a.request.DetectorConfigJson, &cfg); err != nil {
		t.Fatal(err)
	}
	if string(cfg["enabled_detectors"]) != "[]" || len(a.request.EnabledDetectors) != 0 {
		t.Fatalf("empty detector selection lost: %s", a.request.DetectorConfigJson)
	}
}

func TestPerStreamAnalysisSettingsReachAnalyzerSession(t *testing.T) {
	s, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.PutSetting(ctx, "notifications", `{"enabled_detectors":["person"],"analysis_fps":8}`); err != nil {
		t.Fatal(err)
	}
	a := &analyzerMock{}
	m := NewManager(s, nil, nil, a)
	st, _ := s.GetStream(ctx, "cam1")
	st.AnalysisResolution = "720p"
	st.AnalysisFPS = 12
	if err := m.StartAnalysis(ctx, *st); err != nil {
		t.Fatal(err)
	}
	if a.request.GetTargetFps() != 12 {
		t.Fatalf("per-stream FPS=%d, want 12", a.request.GetTargetFps())
	}
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(a.request.DetectorConfigJson, &cfg); err != nil {
		t.Fatal(err)
	}
	var resolution string
	if err := json.Unmarshal(cfg["analysis_resolution"], &resolution); err != nil || resolution != "720p" {
		t.Fatalf("analysis resolution in detector config=%q, err=%v", resolution, err)
	}

	st.AnalysisResolution = "original"
	st.AnalysisFPS = 0
	if err := m.StartAnalysis(ctx, *st); err != nil {
		t.Fatal(err)
	}
	if a.request.GetTargetFps() != 8 {
		t.Fatalf("inherited global FPS=%d, want 8", a.request.GetTargetFps())
	}
	if err := json.Unmarshal(a.request.DetectorConfigJson, &cfg); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(cfg["analysis_resolution"], &resolution); err != nil || resolution != "original" {
		t.Fatalf("default analysis resolution=%q, err=%v", resolution, err)
	}
}

func TestAnalysisDisabledStillBootstrapsMediaWithoutRestartingAnalysis(t *testing.T) {
	s, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mini, err := miniredis.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mini.Close()
	rdb := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	defer rdb.Close()
	ctx := context.Background()
	if err := rdb.Set(ctx, "stream:analysis:off:cam1", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	media, analyzer := &mediaMock{}, &analyzerMock{}
	m := NewManager(s, rdb, media, analyzer)
	m.BootstrapStreams(ctx)
	st, _ := s.GetStream(ctx, "cam1")
	if err := m.StartStream(ctx, *st); err != nil {
		t.Fatal(err)
	}
	if media.ensured != 2 || analyzer.opened != 0 {
		t.Fatalf("media=%d analyzer=%d; expected media available and analysis stopped", media.ensured, analyzer.opened)
	}
}
