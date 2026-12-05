package grpcserver

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/observability"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// UnaryRequestLogging must precede authentication so rejected requests are logged.
func UnaryRequestLogging() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		started := time.Now()
		md, _ := metadata.FromIncomingContext(ctx)
		id := ""
		if values := md.Get("x-request-id"); len(values) == 1 {
			id = values[0]
		}
		id = observability.RequestID(id)
		response, err := handler(ctx, req)
		code := status.Code(err)
		if err == nil && (strings.HasSuffix(info.FullMethod, "/Health") || strings.HasSuffix(info.FullMethod, "/SignMediaURL") || strings.HasSuffix(info.FullMethod, "/QuerySegments")) {
			return response, err
		}
		streamID := ""
		if request, ok := req.(interface{ GetStreamId() string }); ok {
			if value := request.GetStreamId(); len(value) <= 128 && mediapath.ValidStreamID(value) {
				streamID = value
			}
		}
		level := "INFO"
		if code != codes.OK {
			level = "WARN"
		}
		log.Printf("[media][grpc] level=%s request_id=%q method=%q stream_id=%q code=%s elapsed_ms=%d reason=%s", level, id, info.FullMethod, streamID, code, time.Since(started).Milliseconds(), observability.ErrorKind(err))
		return response, err
	}
}
