// Package auth implements API-key authentication of inter-service gRPC calls.
// The key travels in the "x-api-key" gRPC metadata header.
package auth

import (
	"context"
	"crypto/subtle"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const MetadataKey = "x-api-key"

// ServerInterceptor rejects every call without a valid API key with UNAUTHENTICATED.
// It protects all methods, since it is installed as a server-wide interceptor.
func ServerInterceptor(apiKey string) grpc.UnaryServerInterceptor {
	expected := []byte(apiKey)
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		values := md.Get(MetadataKey)
		if len(values) == 0 {
			return nil, status.Error(codes.Unauthenticated, "missing API key")
		}
		if subtle.ConstantTimeCompare([]byte(values[0]), expected) != 1 {
			return nil, status.Error(codes.Unauthenticated, "invalid API key")
		}
		return handler(ctx, req)
	}
}

// ClientInterceptor attaches the API key to every outgoing call.
func ClientInterceptor(apiKey string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx = metadata.AppendToOutgoingContext(ctx, MetadataKey, apiKey)
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
