package grpcserver

import (
	"context"
	"testing"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestExportClipReportsMissingHistoricalRecording(t *testing.T) {
	s, _, _, _, _, _ := newSigningArchiveFixture(t)
	// The fixture has real recordings far later than this historical window.
	clip, err := s.ExportClip(context.Background(), &mediav1.ExportClipRequest{
		StreamId: "cam1", StartPts: 3000, EndPts: 3000, PreMs: 1000, PostMs: 1000,
	})
	if clip != nil || status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("missing footage must report a permanent precondition failure: clip=%+v err=%v", clip, err)
	}
}
