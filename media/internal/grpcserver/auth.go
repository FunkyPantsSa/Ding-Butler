package grpcserver

import (
	"context"
	"crypto/hmac"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func authorizeService(ctx context.Context, token string) error {
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get("authorization")
	if token == "" || len(values) != 1 || !hmac.Equal([]byte(values[0]), []byte("Bearer "+token)) {
		return status.Error(codes.Unauthenticated, "invalid internal service credential")
	}
	return nil
}

func UnaryServiceAuth(token string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if err := authorizeService(ctx, token); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

func StreamServiceAuth(token string) grpc.StreamServerInterceptor {
	return func(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := authorizeService(stream.Context(), token); err != nil {
			return err
		}
		return handler(srv, stream)
	}
}
