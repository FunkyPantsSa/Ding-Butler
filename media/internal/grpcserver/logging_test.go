package grpcserver

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestGRPCRequestLoggingCorrelatesErrorsWithoutLoggingPayload(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-request-id", "request-123", "authorization", "Bearer test-secret-token"))
	req := &mediav1.EnsureStreamRequest{StreamId: "cam1", SourceUrl: "rtsp://test-user:test-secret-password@camera/private"}
	info := &grpc.UnaryServerInfo{FullMethod: "/media.v1.MediaService/EnsureStream"}
	_, err := UnaryRequestLogging()(ctx, req, info, func(context.Context, any) (any, error) {
		return nil, status.Error(codes.Unavailable, "could not reach secret-camera-url")
	})
	if status.Code(err) != codes.Unavailable {
		t.Fatal("interceptor changed the RPC status")
	}
	for _, want := range []string{`request_id="request-123"`, `stream_id="cam1"`, "code=Unavailable", "elapsed_ms="} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing %s in %s", want, output.String())
		}
	}
	if strings.Contains(output.String(), "secret-") || strings.Contains(output.String(), "rtsp://") {
		t.Fatalf("RPC credentials leaked: %s", output.String())
	}
}
