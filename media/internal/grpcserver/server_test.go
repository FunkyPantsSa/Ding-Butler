package grpcserver

import (
	"context"
	"database/sql"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/miaccount"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func TestSnapshotPurposeRoutesOverGRPC(t *testing.T) {
	// Exercise the generated protobuf field and server mapping together, without
	// cameras, external binaries, or a network listener.
	t.Setenv("PATH", "")
	root := t.TempDir()
	rec, err := recorder.New(filepath.Join(root, "media.db"), filepath.Join(root, "segments"),
		filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, true, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rec.Close() })

	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	mediav1.RegisterMediaServiceServer(server, &Server{rec: rec})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	t.Cleanup(func() { _ = listener.Close() })
	conn, err := grpc.NewClient("passthrough:///snapshot-test",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := mediav1.NewMediaServiceClient(conn)

	for _, tc := range []struct {
		name    string
		purpose mediav1.SnapshotPurpose
		prefix  string
	}{
		{"default", mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_UNSPECIFIED, "images/snapshots/"},
		{"calibration", mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_CALIBRATION, "basemaps/"},
		{"event", mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_EVENT, "images/events/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ack, err := client.GetSnapshot(ctx, &mediav1.GetSnapshotRequest{
				StreamId: "cam1", Pts: 123, Purpose: tc.purpose,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(ack.Path, tc.prefix) {
				t.Fatalf("path %q does not use purpose prefix %q", ack.Path, tc.prefix)
			}
			if ack.Pts != 123 || ack.WallTimeMs <= 0 {
				t.Fatalf("snapshot metadata missing: %v", ack)
			}
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err = client.GetSnapshot(ctx, &mediav1.GetSnapshotRequest{StreamId: "cam1", Purpose: 99})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unknown purpose error = %v, want InvalidArgument", err)
	}

	// A copied export keeps the original segment interval, which can extend
	// beyond the requested clip. Verify that interval survives the gRPC wire.
	if err := os.MkdirAll(filepath.Join(root, "segments/cam1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "segments/cam1/video.mp4"), []byte("recorded video"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "media.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO segments
		(segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at)
		VALUES ('video', 'cam1', 'segments/cam1/video.mp4', 1000, 6000, 1000, 6000, 'h264', 6000)`); err != nil {
		t.Fatal(err)
	}
	clip, err := client.ExportClip(ctx, &mediav1.ExportClipRequest{StreamId: "cam1", StartPts: 3000, EndPts: 3000, PreMs: 1000, PostMs: 1000})
	if err != nil || clip.GetStartWallMs() != 1000 || clip.GetEndWallMs() != 6000 {
		t.Fatalf("gRPC clip interval=%+v, err=%v", clip, err)
	}
}

func TestEnsureStreamAdvertisesRemoteRTSPButRecordsLocally(t *testing.T) {
	t.Setenv("PATH", "")
	root := t.TempDir()
	// HasBinary is enough here; do not start a subprocess or contact a camera.
	bin := filepath.Join(root, "go2rtc")
	if err := os.WriteFile(bin, []byte("stand-in"), 0o755); err != nil {
		t.Fatal(err)
	}
	rtc := go2rtc.NewManager(bin, ":1984", ":8554", ":8555", filepath.Join(root, "go2rtc.yaml"), true)
	rec, err := recorder.New(filepath.Join(root, "media.db"), filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, true, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	// Cancellation prevents the recorder from issuing any go2rtc HTTP requests.
	rootCtx, cancel := context.WithCancel(context.Background())
	cancel()
	s := New(rootCtx, config.Config{AdvertisedRTSPBase: "rtsp://media:8554"}, rtc,
		miaccount.NewManager(filepath.Join(root, "creds.json")), nil, rec, nil)
	for _, tc := range []struct{ id, source, want string }{
		{"real", "rtsp://camera.test/live", "rtsp://media:8554/real"},
		{"mock", "mock://mock", "mock://mock"},
		{"file", "/tmp/video.mp4", "/tmp/video.mp4"},
	} {
		ack, err := s.EnsureStream(context.Background(), &mediav1.EnsureStreamRequest{StreamId: tc.id, SourceUrl: tc.source})
		if err != nil {
			t.Fatal(err)
		}
		if ack.InternalRtspUrl != tc.want {
			t.Fatalf("%s advertised URL=%q want=%q", tc.id, ack.InternalRtspUrl, tc.want)
		}
	}
	if got := rtc.InternalRTSPURL("real"); got != "rtsp://127.0.0.1:8554/real" {
		t.Fatalf("local recorder URL was changed to %q", got)
	}
	s.cfg.AdvertisedRTSPBase = ""
	ack, err := s.EnsureStream(context.Background(), &mediav1.EnsureStreamRequest{StreamId: "default", SourceUrl: "rtsp://camera.test/live"})
	if err != nil || ack.InternalRtspUrl != "rtsp://127.0.0.1:8554/default" {
		t.Fatalf("default advertised URL: %v %v", ack, err)
	}
}
