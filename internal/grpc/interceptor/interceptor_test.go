package interceptor_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/zhelnovape/template/internal/grpc/interceptor"
	"github.com/zhelnovape/template/internal/infra/telemetry"
)

var info = &grpc.UnaryServerInfo{FullMethod: "/tripgo.trip.v1.TripService/GetTrip"}

func okHandler(context.Context, any) (any, error) { return "ok", nil }

func TestRecover(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	intercept := interceptor.Recover(slog.New(slog.NewJSONHandler(&logs, nil)))

	resp, err := intercept(context.Background(), nil, info, func(context.Context, any) (any, error) {
		panic("boom")
	})

	assert.Nil(t, resp)
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.NotContains(t, err.Error(), "boom")
	assert.Contains(t, logs.String(), "panic recovered")
	assert.Contains(t, logs.String(), "boom")
}

func TestRecover_PassesThrough(t *testing.T) {
	t.Parallel()

	intercept := interceptor.Recover(slog.New(slog.DiscardHandler))

	resp, err := intercept(context.Background(), nil, info, okHandler)

	require.NoError(t, err)
	assert.Equal(t, "ok", resp)
}

func TestLogging(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err   error
		level string
		code  string
	}{
		"ok":       {err: nil, level: "INFO", code: "OK"},
		"client":   {err: status.Error(codes.NotFound, "x"), level: "INFO", code: "NotFound"},
		"internal": {err: status.Error(codes.Internal, "x"), level: "ERROR", code: "Internal"},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer
			intercept := interceptor.Logging(slog.New(slog.NewJSONHandler(&logs, nil)))

			_, err := intercept(context.Background(), nil, info, func(context.Context, any) (any, error) {
				return nil, tc.err
			})
			require.Equal(t, tc.err, err)

			var record map[string]any
			require.NoError(t, json.Unmarshal(logs.Bytes(), &record))
			assert.Equal(t, tc.level, record["level"])
			assert.Equal(t, tc.code, record["code"])
			assert.Equal(t, "tripgo.trip.v1.TripService/GetTrip", record["method"])
		})
	}
}

func TestMetrics(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	intercept, err := interceptor.Metrics(provider.Meter("test"))
	require.NoError(t, err)

	_, _ = intercept(context.Background(), nil, info, okHandler)
	_, _ = intercept(context.Background(), nil, info, func(context.Context, any) (any, error) {
		return nil, status.Error(codes.NotFound, "x")
	})

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	require.Len(t, rm.ScopeMetrics, 1)
	require.Len(t, rm.ScopeMetrics[0].Metrics, 1)

	m := rm.ScopeMetrics[0].Metrics[0]
	assert.Equal(t, "rpc.server.duration", m.Name)

	hist, ok := m.Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	require.Len(t, hist.DataPoints, 2)

	got := map[int64]uint64{}
	for _, dp := range hist.DataPoints {
		method, _ := dp.Attributes.Value("rpc.method")
		assert.Equal(t, "tripgo.trip.v1.TripService/GetTrip", method.AsString())
		code, _ := dp.Attributes.Value("rpc.grpc.status_code")
		got[code.AsInt64()] = dp.Count
	}
	assert.Equal(t, map[int64]uint64{int64(codes.OK): 1, int64(codes.NotFound): 1}, got)
}

func TestTracing_ContinuesIncomingTrace(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	propagator := propagation.TraceContext{}
	intercept := interceptor.Tracing(provider, propagator)

	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
	parent := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled, Remote: true,
	}))
	md := metadata.MD{}
	propagator.Inject(parent, telemetry.MetadataCarrier(md))
	ctx := metadata.NewIncomingContext(context.Background(), md)

	_, err := intercept(ctx, nil, info, func(ctx context.Context, _ any) (any, error) {
		assert.True(t, trace.SpanContextFromContext(ctx).IsValid())
		return nil, status.Error(codes.Internal, "x")
	})
	require.Error(t, err)

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, traceID, spans[0].SpanContext().TraceID())
	assert.Equal(t, spanID, spans[0].Parent().SpanID())
	assert.Equal(t, trace.SpanKindServer, spans[0].SpanKind())
	assert.Equal(t, "tripgo.trip.v1.TripService/GetTrip", spans[0].Name())
	assert.Equal(t, "Error", spans[0].Status().Code.String())
}

func TestTracing_ClientErrorIsNotSpanError(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	intercept := interceptor.Tracing(provider, propagation.TraceContext{})

	_, err := intercept(context.Background(), nil, info, func(context.Context, any) (any, error) {
		return nil, status.Error(codes.NotFound, "x")
	})
	require.Error(t, err)

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, "Unset", spans[0].Status().Code.String())
}

var streamInfo = &grpc.StreamServerInfo{FullMethod: "/tripgo.trip.v1.TripService/WatchTripPositions", IsServerStream: true}

type fakeStream struct {
	grpc.ServerStream

	ctx context.Context
}

func (f *fakeStream) Context() context.Context { return f.ctx }

func TestStreamRecover(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	intercept := interceptor.StreamRecover(slog.New(slog.NewJSONHandler(&logs, nil)))

	err := intercept(nil, &fakeStream{ctx: context.Background()}, streamInfo, func(any, grpc.ServerStream) error {
		panic("boom")
	})

	assert.Equal(t, codes.Internal, status.Code(err))
	assert.NotContains(t, err.Error(), "boom")
	assert.Contains(t, logs.String(), "panic recovered")
}

func TestStreamRecover_PassesThrough(t *testing.T) {
	t.Parallel()

	intercept := interceptor.StreamRecover(slog.New(slog.DiscardHandler))
	want := status.Error(codes.NotFound, "x")

	err := intercept(nil, &fakeStream{ctx: context.Background()}, streamInfo, func(any, grpc.ServerStream) error {
		return want
	})

	assert.Equal(t, want, err)
}

func TestStreamLogging(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	intercept := interceptor.StreamLogging(slog.New(slog.NewJSONHandler(&logs, nil)))

	err := intercept(nil, &fakeStream{ctx: context.Background()}, streamInfo, func(any, grpc.ServerStream) error {
		return status.Error(codes.ResourceExhausted, "slow")
	})
	require.Error(t, err)

	var record map[string]any
	require.NoError(t, json.Unmarshal(logs.Bytes(), &record))
	assert.Equal(t, "INFO", record["level"])
	assert.Equal(t, "ResourceExhausted", record["code"])
	assert.Equal(t, "tripgo.trip.v1.TripService/WatchTripPositions", record["method"])
}

func TestStreamMetrics(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	intercept, err := interceptor.StreamMetrics(provider.Meter("test"))
	require.NoError(t, err)

	require.NoError(t, intercept(nil, &fakeStream{ctx: context.Background()}, streamInfo, func(any, grpc.ServerStream) error {
		return nil
	}))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	require.Len(t, rm.ScopeMetrics, 1)
	require.Len(t, rm.ScopeMetrics[0].Metrics, 1)

	m := rm.ScopeMetrics[0].Metrics[0]
	assert.Equal(t, "rpc.server.duration", m.Name)
	hist, ok := m.Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	require.Len(t, hist.DataPoints, 1)
	method, _ := hist.DataPoints[0].Attributes.Value("rpc.method")
	assert.Equal(t, "tripgo.trip.v1.TripService/WatchTripPositions", method.AsString())
}

func TestStreamTracing_ContinuesIncomingTraceAndPassesSpanToHandler(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	propagator := propagation.TraceContext{}
	intercept := interceptor.StreamTracing(provider, propagator)

	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
	parent := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled, Remote: true,
	}))
	md := metadata.MD{}
	propagator.Inject(parent, telemetry.MetadataCarrier(md))
	ctx := metadata.NewIncomingContext(context.Background(), md)

	err := intercept(nil, &fakeStream{ctx: ctx}, streamInfo, func(_ any, ss grpc.ServerStream) error {
		assert.Equal(t, traceID, trace.SpanContextFromContext(ss.Context()).TraceID())
		return nil
	})
	require.NoError(t, err)

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, traceID, spans[0].SpanContext().TraceID())
	assert.Equal(t, spanID, spans[0].Parent().SpanID())
	assert.Equal(t, trace.SpanKindServer, spans[0].SpanKind())
	assert.Equal(t, "tripgo.trip.v1.TripService/WatchTripPositions", spans[0].Name())
}
