package main

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5/middleware"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestServiceClientsReplaceBrowserMetadata(t *testing.T) {
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs("authorization", "Bearer browser", "cookie", "session=browser", "x-browser-secret", "private"))
	check := func(ctx context.Context) {
		t.Helper()
		md, _ := metadata.FromOutgoingContext(ctx)
		values := md.Get("authorization")
		if len(values) != 1 || values[0] != "Bearer configured-service-token" || len(md) != 1 {
			t.Fatal("browser metadata was forwarded or internal service credential missing")
		}
	}
	called := false
	err := serviceUnaryAuth("configured-service-token")(ctx, "/test/Unary", nil, nil, nil, func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		called = true
		check(ctx)
		return nil
	})
	if err != nil || !called {
		t.Fatalf("unary auth: called=%v err=%v", called, err)
	}
	called = false
	_, err = serviceStreamAuth("configured-service-token")(ctx, nil, nil, "/test/Stream", func(ctx context.Context, _ *grpc.StreamDesc, _ *grpc.ClientConn, _ string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
		called = true
		check(ctx)
		return nil, nil
	})
	if err != nil || !called {
		t.Fatalf("stream auth: called=%v err=%v", called, err)
	}
}

func TestServiceContextCorrelatesWithoutForwardingBrowserMetadata(t *testing.T) {
	ctx := context.WithValue(context.Background(), middleware.RequestIDKey, "generated-request-id")
	ctx = metadata.NewOutgoingContext(ctx, metadata.Pairs("cookie", "session=private", "x-request-id", "browser-id"))
	ctx, err := serviceContext(ctx, "configured-token")
	if err != nil {
		t.Fatal(err)
	}
	md, _ := metadata.FromOutgoingContext(ctx)
	if len(md) != 2 || len(md.Get("x-request-id")) != 1 || md.Get("x-request-id")[0] != "generated-request-id" || len(md.Get("cookie")) != 0 {
		t.Fatalf("incorrect correlation metadata: keys=%d", len(md))
	}
}

func TestServiceClientsFailClosedWithoutToken(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	called := false
	ctx := context.WithValue(context.Background(), middleware.RequestIDKey, "failed-auth-request-id")
	err := serviceUnaryAuth("")(ctx, "/test/Unary", nil, nil, nil, func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
		called = true
		return nil
	})
	if called || status.Code(err) != codes.Unauthenticated {
		t.Fatal("unconfigured unary client sent an unauthenticated RPC")
	}
	if !strings.Contains(output.String(), `request_id="failed-auth-request-id"`) {
		t.Fatal("service authentication failure lost the correlation ID")
	}
	_, err = serviceStreamAuth("")(context.Background(), nil, nil, "/test/Stream", func(context.Context, *grpc.StreamDesc, *grpc.ClientConn, string, ...grpc.CallOption) (grpc.ClientStream, error) {
		called = true
		return nil, nil
	})
	if called || status.Code(err) != codes.Unauthenticated {
		t.Fatal("unconfigured stream client sent an unauthenticated RPC")
	}
}
