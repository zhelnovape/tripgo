package interceptor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

func Metrics(meter metric.Meter) (grpc.UnaryServerInterceptor, error) {
	record, err := newRecorder(meter)
	if err != nil {
		return nil, err
	}

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		record(ctx, info.FullMethod, start, err)
		return resp, err
	}, nil
}

func StreamMetrics(meter metric.Meter) (grpc.StreamServerInterceptor, error) {
	record, err := newRecorder(meter)
	if err != nil {
		return nil, err
	}

	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		start := time.Now()
		err := handler(srv, ss)
		record(ss.Context(), info.FullMethod, start, err)
		return err
	}, nil
}

func newRecorder(meter metric.Meter) (func(ctx context.Context, fullMethod string, start time.Time, err error), error) {
	duration, err := meter.Float64Histogram(
		"rpc.server.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Duration of inbound gRPC calls."),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10),
	)
	if err != nil {
		return nil, fmt.Errorf("create rpc server duration histogram: %w", err)
	}

	return func(ctx context.Context, fullMethod string, start time.Time, err error) {
		duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(
			attribute.String("rpc.method", strings.TrimPrefix(fullMethod, "/")),
			attribute.Int("rpc.grpc.status_code", int(status.Code(err))),
		))
	}, nil
}
