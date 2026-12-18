package tripcommands_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/mock/gomock"

	"github.com/zhelnovape/template/internal/consumer/tripcommands"
	"github.com/zhelnovape/template/internal/domain/trip"
	"github.com/zhelnovape/template/internal/infra/kafka"
	"github.com/zhelnovape/template/internal/model"
	"github.com/zhelnovape/template/internal/usecase/command/createtrip"
)

const (
	dlqTopic = "trip.commands.v1.dlq"
	topic    = "trip.commands.v1"

	reasonInvalidMessage = "invalid_message"
	reasonValidation     = "validation"
)

var now = time.Date(2026, 8, 24, 12, 5, 0, 0, time.UTC)

type deps struct {
	usecase *MockcreateTripCommand
	dlq     *MockdlqPublisher
	clock   *Mockclock
	reader  *sdkmetric.ManualReader
}

func newHandler(t *testing.T) (*tripcommands.Handler, deps) {
	t.Helper()

	ctrl := gomock.NewController(t)
	d := deps{
		usecase: NewMockcreateTripCommand(ctrl),
		dlq:     NewMockdlqPublisher(ctrl),
		clock:   NewMockclock(ctrl),
		reader:  sdkmetric.NewManualReader(),
	}

	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(d.reader)).Meter("test")
	h, err := tripcommands.New(d.usecase, d.dlq, dlqTopic, d.clock, slog.New(slog.DiscardHandler), meter)
	require.NoError(t, err)
	return h, d
}

func (d deps) consumed(t *testing.T) map[string]int64 {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, d.reader.Collect(context.Background(), &rm))

	got := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			require.Equal(t, "tripgo.commands.consumed", m.Name)
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, dp := range sum.DataPoints {
				result, _ := dp.Attributes.Value("result")
				got[result.AsString()] += dp.Value
			}
		}
	}
	return got
}

func validPayload(commandID, driverID uuid.UUID) string {
	return fmt.Sprintf(`{
		"command_id": %q,
		"user_id": "5cb72c04-7650-45c9-a79b-bcdba0631e0c",
		"driver_id": %q,
		"start_point": {"latitude": 59.9398, "longitude": 30.3146},
		"end_point": {"latitude": 59.9290, "longitude": 30.3626},
		"price": 1450,
		"issued_at": "2026-08-24T12:00:00Z",
		"extra_field": "ignored"
	}`, commandID, driverID)
}

func newRecord(value string) kafka.Record {
	return kafka.Record{
		Topic:     topic,
		Partition: 2,
		Offset:    17,
		Key:       []byte("driver-key"),
		Value:     []byte(value),
		Headers:   []kafka.Header{{Key: "content-type", Value: []byte("application/json")}},
	}
}

func headerMap(msg kafka.Message) map[string]string {
	out := make(map[string]string, len(msg.Headers))
	for _, h := range msg.Headers {
		out[h.Key] = string(h.Value)
	}
	return out
}

func TestHandler_CreatesTrip(t *testing.T) {
	t.Parallel()

	h, d := newHandler(t)
	commandID, driverID := uuid.New(), uuid.New()

	d.usecase.EXPECT().Execute(gomock.Any(), model.CreateTripCommand{
		CommandID: commandID,
		Trip: model.CreateTrip{
			UserID:   uuid.MustParse("5cb72c04-7650-45c9-a79b-bcdba0631e0c"),
			DriverID: driverID,
			Start:    trip.Point{Latitude: 59.9398, Longitude: 30.3146},
			End:      trip.Point{Latitude: 59.9290, Longitude: 30.3626},
			Price:    1450,
		},
	}).Return(createtrip.ResultCreated, nil)

	err := h.Handle(context.Background(), newRecord(validPayload(commandID, driverID)))

	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"ok": 1}, d.consumed(t))
}

func TestHandler_DuplicateIsNotSentToDLQ(t *testing.T) {
	t.Parallel()

	h, d := newHandler(t)
	d.usecase.EXPECT().Execute(gomock.Any(), gomock.Any()).Return(createtrip.ResultDuplicate, nil)

	err := h.Handle(context.Background(), newRecord(validPayload(uuid.New(), uuid.New())))

	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"duplicate": 1}, d.consumed(t))
}

func TestHandler_SendsToDLQ(t *testing.T) {
	t.Parallel()

	valid := validPayload(uuid.New(), uuid.New())

	tests := []struct {
		name       string
		payload    string
		usecaseErr error
		wantReason string
	}{
		{name: "not json", payload: "{broken", wantReason: reasonInvalidMessage},
		{name: "empty body", payload: "", wantReason: reasonInvalidMessage},
		{name: "json array", payload: "[]", wantReason: reasonInvalidMessage},
		{name: "trailing data", payload: valid + "{}", wantReason: reasonInvalidMessage},
		{name: "wrong field type", payload: `{"command_id":"x"}`, wantReason: reasonInvalidMessage},
		{name: "price is not an integer", payload: `{"price": 14.5}`, wantReason: reasonInvalidMessage},
		{name: "missing command id", payload: `{}`, wantReason: reasonValidation},
		{
			name:       "missing end point",
			payload:    fmt.Sprintf(`{"command_id":%q,"user_id":%q,"driver_id":%q,"start_point":{"latitude":1,"longitude":2},"price":1,"issued_at":"2026-08-24T12:00:00Z"}`, uuid.New(), uuid.New(), uuid.New()),
			wantReason: reasonValidation,
		},
		{
			name:       "missing latitude",
			payload:    fmt.Sprintf(`{"command_id":%q,"user_id":%q,"driver_id":%q,"start_point":{"longitude":2},"end_point":{"latitude":1,"longitude":2},"price":1,"issued_at":"2026-08-24T12:00:00Z"}`, uuid.New(), uuid.New(), uuid.New()),
			wantReason: reasonValidation,
		},
		{
			name:       "business validation",
			payload:    valid,
			usecaseErr: fmt.Errorf("create trip: %w", &trip.ValidationError{Field: "price", Reason: "must not be negative"}),
			wantReason: reasonValidation,
		},
		{name: "driver busy", payload: valid, usecaseErr: fmt.Errorf("create trip: %w", trip.ErrDriverBusy), wantReason: "driver_busy"},
		{name: "internal error", payload: valid, usecaseErr: errors.New("connection refused"), wantReason: "processing_error"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h, d := newHandler(t)
			if tt.usecaseErr != nil {
				d.usecase.EXPECT().Execute(gomock.Any(), gomock.Any()).Return(createtrip.Result(0), tt.usecaseErr)
			}
			d.clock.EXPECT().Now().Return(now)

			rec := newRecord(tt.payload)
			var sent kafka.Message
			d.dlq.EXPECT().Publish(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, msg kafka.Message) error {
					sent = msg
					return nil
				})

			require.NoError(t, h.Handle(context.Background(), rec))

			assert.Equal(t, dlqTopic, sent.Topic)
			assert.Equal(t, rec.Key, sent.Key)
			assert.Equal(t, rec.Value, sent.Value)

			headers := headerMap(sent)
			assert.Equal(t, tt.wantReason, headers["dlq.reason"])
			assert.NotEmpty(t, headers["dlq.error"])
			assert.Equal(t, topic, headers["dlq.original_topic"])
			assert.Equal(t, "2", headers["dlq.original_partition"])
			assert.Equal(t, "17", headers["dlq.original_offset"])
			assert.Equal(t, "2026-08-24T12:05:00Z", headers["dlq.occurred_at"])
			assert.Equal(t, "application/json", headers["content-type"])

			assert.Equal(t, map[string]int64{"dlq": 1}, d.consumed(t))
		})
	}
}

func TestHandler_DLQFailureIsReturned(t *testing.T) {
	t.Parallel()

	h, d := newHandler(t)
	dlqErr := errors.New("broker is down")
	d.clock.EXPECT().Now().Return(now)
	d.dlq.EXPECT().Publish(gomock.Any(), gomock.Any()).Return(dlqErr)

	err := h.Handle(context.Background(), newRecord("{broken"))

	require.ErrorIs(t, err, dlqErr)
	var retryErr *kafka.RetryError
	require.ErrorAs(t, err, &retryErr)
	assert.Empty(t, d.consumed(t))
}

func TestHandler_DLQRetryRepeatsOnlyPublishing(t *testing.T) {
	t.Parallel()

	h, d := newHandler(t)
	cmd := validPayload(uuid.New(), uuid.New())
	d.usecase.EXPECT().Execute(gomock.Any(), gomock.Any()).
		Return(createtrip.Result(0), trip.ErrDriverBusy).Times(1)
	d.clock.EXPECT().Now().Return(now).Times(1)

	var sent []kafka.Message
	gomock.InOrder(
		d.dlq.EXPECT().Publish(gomock.Any(), gomock.Any()).Return(errors.New("broker is down")),
		d.dlq.EXPECT().Publish(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, msg kafka.Message) error {
				sent = append(sent, msg)
				return nil
			}),
	)

	err := h.Handle(context.Background(), newRecord(cmd))
	var retryErr *kafka.RetryError
	require.ErrorAs(t, err, &retryErr)
	assert.Empty(t, d.consumed(t))

	require.NoError(t, retryErr.Retry(context.Background()))
	require.Len(t, sent, 1)
	assert.Equal(t, map[string]int64{"dlq": 1}, d.consumed(t))
}

func TestHandler_CancelledContextIsNotSentToDLQ(t *testing.T) {
	t.Parallel()

	h, d := newHandler(t)
	ctx, cancel := context.WithCancel(context.Background())
	d.usecase.EXPECT().Execute(gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, model.CreateTripCommand) (createtrip.Result, error) {
			cancel()
			return 0, context.Canceled
		})

	err := h.Handle(ctx, newRecord(validPayload(uuid.New(), uuid.New())))

	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, d.consumed(t))
}
