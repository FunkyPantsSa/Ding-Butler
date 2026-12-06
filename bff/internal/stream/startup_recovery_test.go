package stream

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "github.com/ding-butler/mi-butler/api/gen/go/common/v1"
	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/miniredis"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type startupMediaMock struct {
	mediav1.MediaServiceClient
	ensure func(context.Context, ...grpc.CallOption) (*mediav1.StreamInfo, error)
	active string
}

func (m *startupMediaMock) Health(context.Context, *commonv1.Empty, ...grpc.CallOption) (*commonv1.HealthAck, error) {
	return &commonv1.HealthAck{Details: map[string]string{"recording_streams": m.active}}, nil
}

func TestPatrolRestoresMissingRecorderWithFreshAnalyzerLease(t *testing.T) {
	calls := 0
	media := &startupMediaMock{ensure: func(context.Context, ...grpc.CallOption) (*mediav1.StreamInfo, error) {
		calls++
		return &mediav1.StreamInfo{InternalRtspUrl: "mock://cam1"}, nil
	}, active: `["cam1"]`}
	analyzer := &analyzerMock{}
	m, _, rdb := setupStartupManager(t, media, analyzer)
	ctx := context.Background()
	m.BootstrapStreams(ctx)
	m.checkLeases(ctx)
	if calls != 1 || analyzer.opened != 1 {
		t.Fatalf("healthy camera was reopened: media=%d analyzer=%d", calls, analyzer.opened)
	}
	media.active = "[]"
	if err := rdb.Del(ctx, "lock:lease_patrol").Err(); err != nil {
		t.Fatal(err)
	}
	m.checkLeases(ctx)
	if calls != 2 || analyzer.opened != 1 {
		t.Fatalf("missing recording was not restored independently: media=%d analyzer=%d", calls, analyzer.opened)
	}
}

func (m *startupMediaMock) EnsureStream(ctx context.Context, _ *mediav1.EnsureStreamRequest, opts ...grpc.CallOption) (*mediav1.StreamInfo, error) {
	return m.ensure(ctx, opts...)
}

func setupStartupManager(t *testing.T, media mediav1.MediaServiceClient, analyzer *analyzerMock) (*Manager, *store.Store, *redis.Client) {
	t.Helper()
	s, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	mini, err := miniredis.Start("127.0.0.1:0")
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { rdb.Close(); mini.Close(); s.Close() })
	return NewManager(s, rdb, media, analyzer), s, rdb
}

func TestBootstrapUnavailableMediaRecoversWithAnalysisStillDisabled(t *testing.T) {
	calls := 0
	media := &startupMediaMock{ensure: func(ctx context.Context, opts ...grpc.CallOption) (*mediav1.StreamInfo, error) {
		calls++
		waitForReady := false
		for _, opt := range opts {
			if ready, ok := opt.(grpc.FailFastCallOption); ok && !ready.FailFast {
				waitForReady = true
			}
		}
		if !waitForReady {
			t.Error("startup EnsureStream must wait for its connection to become ready")
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
			t.Error("startup EnsureStream lost its bounded timeout")
		}
		if calls == 1 {
			return nil, status.Error(codes.Unavailable, "media is starting")
		}
		return &mediav1.StreamInfo{InternalRtspUrl: "mock://cam1"}, nil
	}}
	analyzer := &analyzerMock{}
	m, st, rdb := setupStartupManager(t, media, analyzer)
	ctx := context.Background()
	if err := rdb.Set(ctx, "stream:analysis:off:cam1", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	m.BootstrapStreams(ctx)
	if calls != 1 || analyzer.opened != 0 {
		t.Fatalf("initial startup calls: media=%d analyzer=%d", calls, analyzer.opened)
	}
	m.checkLeases(ctx)
	if calls != 2 || analyzer.opened != 0 {
		t.Fatalf("media was not recovered independently: media=%d analyzer=%d", calls, analyzer.opened)
	}
	if err := rdb.Del(ctx, "lock:lease_patrol").Err(); err != nil {
		t.Fatal(err)
	}
	m.checkLeases(ctx)
	if calls != 2 {
		t.Fatalf("healthy media was restarted by later patrol: calls=%d", calls)
	}
	if !m.IsAnalysisOff(ctx, "cam1") {
		t.Fatal("media recovery changed the user's analysis-off preference")
	}
	stream, err := st.GetStream(ctx, "cam1")
	if err != nil || !stream.Enabled {
		t.Fatalf("media recovery changed the camera's enabled setting: stream=%+v err=%v", stream, err)
	}
}

func TestMediaStartupWaitStopsWhenContextIsCanceled(t *testing.T) {
	started := make(chan struct{})
	var calls atomic.Int32
	media := &startupMediaMock{ensure: func(ctx context.Context, _ ...grpc.CallOption) (*mediav1.StreamInfo, error) {
		calls.Add(1)
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	m, _, _ := setupStartupManager(t, media, &analyzerMock{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); m.BootstrapStreams(ctx) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("startup EnsureStream was not called")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("bootstrap did not stop after cancellation")
	}
	m.checkLeases(ctx)
	if calls.Load() != 1 {
		t.Fatal("canceled patrol attempted media recovery")
	}
	patrolDone := make(chan struct{})
	go func() { defer close(patrolDone); m.RunLeasePatrol(ctx) }()
	select {
	case <-patrolDone:
	case <-time.After(time.Second):
		t.Fatal("lease patrol did not stop after cancellation")
	}
}

func TestAnalyzerStartupAlsoWaitsForConnectionReadiness(t *testing.T) {
	media := &startupMediaMock{ensure: func(context.Context, ...grpc.CallOption) (*mediav1.StreamInfo, error) {
		return &mediav1.StreamInfo{InternalRtspUrl: "mock://cam1"}, nil
	}}
	analyzer := &analyzerMock{}
	m, _, _ := setupStartupManager(t, media, analyzer)
	m.BootstrapStreams(context.Background())
	if analyzer.opened != 1 {
		t.Fatalf("analyzer opened=%d", analyzer.opened)
	}
	for _, opt := range analyzer.options {
		if ready, ok := opt.(grpc.FailFastCallOption); ok && !ready.FailFast {
			return
		}
	}
	t.Fatal("startup OpenSession must wait for its connection to become ready")
}

func TestFailedMediaBootstrapDoesNotRetryDisabledCamera(t *testing.T) {
	calls := 0
	media := &startupMediaMock{ensure: func(context.Context, ...grpc.CallOption) (*mediav1.StreamInfo, error) {
		calls++
		return nil, errors.New("media not ready")
	}}
	m, st, _ := setupStartupManager(t, media, &analyzerMock{})
	ctx := context.Background()
	m.BootstrapStreams(ctx)
	if _, err := st.DB().ExecContext(ctx, `UPDATE streams SET enabled = 0 WHERE id = 'cam1'`); err != nil {
		t.Fatal(err)
	}
	m.checkLeases(ctx)
	if calls != 1 {
		t.Fatal("patrol restarted a camera disabled after bootstrap failure")
	}
}
