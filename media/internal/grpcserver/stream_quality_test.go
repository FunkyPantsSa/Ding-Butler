package grpcserver

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/miaccount"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
)

func TestSourceChangeReopensRecorderEvenWhenInternalRelayURLIsUnchanged(t *testing.T) {
	// A synthetic segment is written immediately when a recording generation
	// starts, so this verifies reconnection without contacting a real camera.
	t.Setenv("PATH", "")
	root := t.TempDir()
	rec, err := recorder.New(filepath.Join(root, "media.db"), filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, true, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	rtc := go2rtc.NewManager("", ":1984", ":8554", ":8555", filepath.Join(root, "go2rtc.yaml"), true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := New(ctx, config.Config{}, rtc, miaccount.NewManager(filepath.Join(root, "creds.json")), nil, rec, nil)
	ensure := func(source string) string {
		ack, err := s.EnsureStream(ctx, &mediav1.EnsureStreamRequest{StreamId: "cam1", SourceUrl: source})
		if err != nil {
			t.Fatal(err)
		}
		return ack.InternalRtspUrl
	}
	count := func() int {
		segments, err := rec.QuerySegments("cam1", 0, time.Now().Add(time.Minute).UnixMilli())
		if err != nil {
			t.Fatal(err)
		}
		return len(segments)
	}
	waitCount := func(want int) {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if count() == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("recording generations=%d want=%d", count(), want)
	}
	oldRelay := ensure("mock://low")
	waitCount(1)
	if sameRelay := ensure("mock://low"); sameRelay != oldRelay || count() != 1 {
		t.Fatal("unchanged source unexpectedly reopened recording")
	}
	if newRelay := ensure("mock://high"); newRelay != oldRelay {
		t.Fatal("test requires a stable internal relay URL")
	}
	waitCount(2)
}
