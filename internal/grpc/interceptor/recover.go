package interceptor

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"

	"google.golang.org/grpc"

	"github.com/zhelnovape/template/internal/grpc/grpcerror"
)

func Recover(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}

			logger.ErrorContext(ctx, "panic recovered",
				"panic", fmt.Sprint(rec),
				"stack", string(debug.Stack()),
			)
			resp = nil
			err = grpcerror.Status(fmt.Errorf("panic recovered: %v", rec))
		}()

		return handler(ctx, req)
	}
}
