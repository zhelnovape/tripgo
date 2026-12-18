package interceptor

import (
	"context"

	"google.golang.org/grpc"
)

type contextStream struct {
	grpc.ServerStream

	ctx context.Context
}

func (s *contextStream) Context() context.Context {
	return s.ctx
}
