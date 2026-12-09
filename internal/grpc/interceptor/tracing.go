package interceptor

import (
	"context"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/zhelnovape/template/internal/infra/telemetry"
)

const tracerName = "github.com/zhelnovape/template/internal/grpc/interceptor"

func Tracing(tp trace.TracerProvider, propagator propagation.TextMapPropagator) grpc.UnaryServerInterceptor {
	tracer := tp.Tracer(tracerName)

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, span := startServerSpan(ctx, tracer, propagator, info.FullMethod)
		defer span.End()

		resp, err := handler(ctx, req)
		finishServerSpan(span, err)
		return resp, err
	}
}

func StreamTracing(tp trace.TracerProvider, propagator propagation.TextMapPropagator) grpc.StreamServerInterceptor {
	tracer := tp.Tracer(tracerName)

	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, span := startServerSpan(ss.Context(), tracer, propagator, info.FullMethod)
		defer span.End()

		err := handler(srv, &contextStream{ServerStream: ss, ctx: ctx})
		finishServerSpan(span, err)
		return err
	}
}

func startServerSpan(
	ctx context.Context,
	tracer trace.Tracer,
	propagator propagation.TextMapPropagator,
	fullMethod string,
) (context.Context, trace.Span) {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		ctx = propagator.Extract(ctx, telemetry.MetadataCarrier(md))
	}

	service, method := splitMethod(fullMethod)
	return tracer.Start(ctx, service+"/"+method,
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(
			attribute.String("rpc.system", "grpc"),
			attribute.String("rpc.service", service),
			attribute.String("rpc.method", method),
		),
	)
}

func finishServerSpan(span trace.Span, err error) {
	code := status.Code(err)
	span.SetAttributes(attribute.Int("rpc.grpc.status_code", int(code)))
	if isServerFault(code) {
		span.RecordError(err)
		span.SetStatus(codes.Error, code.String())
	}
}

func splitMethod(fullMethod string) (service, method string) {
	service, method, found := strings.Cut(strings.TrimPrefix(fullMethod, "/"), "/")
	if !found {
		return "", service
	}
	return service, method
}

func isServerFault(code grpccodes.Code) bool {
	switch code {
	case grpccodes.Unknown, grpccodes.Internal, grpccodes.DataLoss,
		grpccodes.Unavailable, grpccodes.DeadlineExceeded, grpccodes.Unimplemented:
		return true
	default:
		return false
	}
}
