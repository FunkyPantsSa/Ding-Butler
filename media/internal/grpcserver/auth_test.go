package grpcserver

import (
	"context"
	"net"
	"testing"
	"time"

	commonv1 "github.com/ding-butler/mi-butler/api/gen/go/common/v1"
	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type authTestService struct {
	mediav1.UnimplementedMediaServiceServer
}

func (*authTestService) Health(context.Context, *commonv1.Empty) (*commonv1.HealthAck, error) {
	return &commonv1.HealthAck{Status: "authenticated"}, nil
}

func TestMediaGRPCRequiresServiceCredential(t *testing.T) {
	for _, configured := range []string{"configured-service-token", ""} {
		listener := bufconn.Listen(1024 * 1024)
		server := grpc.NewServer(grpc.UnaryInterceptor(UnaryServiceAuth(configured)), grpc.StreamInterceptor(StreamServiceAuth(configured)))
		mediav1.RegisterMediaServiceServer(server, &authTestService{})
		go server.Serve(listener)
		conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
		if err != nil {
			t.Fatal(err)
		}
		client := mediav1.NewMediaServiceClient(conn)
		for _, values := range [][]string{nil, {"Bearer wrong"}, {"Bearer configured-service-token"}, {"Bearer configured-service-token", "Bearer configured-service-token"}} {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			md := metadata.MD{}
			md.Set("authorization", values...)
			_, err := client.Health(metadata.NewOutgoingContext(ctx, md), &commonv1.Empty{})
			cancel()
			allowed := configured != "" && len(values) == 1 && values[0] == "Bearer "+configured
			if allowed && err != nil || !allowed && status.Code(err) != codes.Unauthenticated {
				t.Fatalf("configured=%v credentialCount=%d allowed=%v error=%v", configured != "", len(values), allowed, err)
			}
		}
		conn.Close()
		server.Stop()
		listener.Close()
	}
}

type authTestStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s authTestStream) Context() context.Context { return s.ctx }

func TestMediaStreamingRPCRequiresServiceCredential(t *testing.T) {
	for _, token := range []string{"", "Bearer wrong", "Bearer configured-service-token"} {
		called := false
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", token))
		err := StreamServiceAuth("configured-service-token")(nil, authTestStream{ctx: ctx}, nil, func(any, grpc.ServerStream) error { called = true; return nil })
		allowed := token == "Bearer configured-service-token"
		if called != allowed || !allowed && status.Code(err) != codes.Unauthenticated || allowed && err != nil {
			t.Fatalf("stream auth allowed=%v called=%v error=%v", allowed, called, err)
		}
	}
}
