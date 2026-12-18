package tripcommands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	domain "github.com/zhelnovape/template/internal/domain/trip"
	"github.com/zhelnovape/template/internal/infra/kafka"
	"github.com/zhelnovape/template/internal/usecase/command/createtrip"
)

const (
	resultOK        = "ok"
	resultDuplicate = "duplicate"
	resultDLQ       = "dlq"

	reasonInvalidMessage  = "invalid_message"
	reasonValidation      = "validation"
	reasonDriverBusy      = "driver_busy"
	reasonProcessingError = "processing_error"
)

type Handler struct {
	usecase  createTripCommand
	dlq      dlqPublisher
	dlqTopic string
	clock    clock
	logger   *slog.Logger
	consumed metric.Int64Counter
}

func New(
	usecase createTripCommand,
	dlq dlqPublisher,
	dlqTopic string,
	clk clock,
	logger *slog.Logger,
	meter metric.Meter,
) (*Handler, error) {
	consumed, err := meter.Int64Counter("tripgo.commands.consumed",
		metric.WithUnit("{command}"),
		metric.WithDescription("Results of processing commands from the broker."),
	)
	if err != nil {
		return nil, fmt.Errorf("create commands consumed counter: %w", err)
	}

	return &Handler{
		usecase:  usecase,
		dlq:      dlq,
		dlqTopic: dlqTopic,
		clock:    clk,
		logger:   logger,
		consumed: consumed,
	}, nil
}

func (h *Handler) Handle(ctx context.Context, rec kafka.Record) error {
	cmd, err := decode(rec.Value)
	if err == nil {
		var result createtrip.Result
		result, err = h.usecase.Execute(ctx, cmd)
		if err == nil {
			h.complete(ctx, rec, cmd.CommandID.String(), result)
			return nil
		}
	}

	if ctx.Err() != nil {
		return fmt.Errorf("handle command: %w", ctx.Err())
	}
	return h.sendToDLQ(ctx, rec, err)
}

func (h *Handler) complete(ctx context.Context, rec kafka.Record, commandID string, result createtrip.Result) {
	if result == createtrip.ResultDuplicate {
		h.count(ctx, resultDuplicate)
		h.logger.InfoContext(ctx, "duplicate command skipped",
			"command_id", commandID,
			"partition", rec.Partition,
			"offset", rec.Offset,
		)
		return
	}

	h.count(ctx, resultOK)
	h.logger.InfoContext(ctx, "command processed",
		"command_id", commandID,
		"partition", rec.Partition,
		"offset", rec.Offset,
	)
}

// sendToDLQ фиксирует результат обработки (причину и сообщение для DLQ) один раз.
// Если публикация не удалась, возвращается kafka.RetryError: consumer повторит
// только отправку, не выполняя команду заново.
func (h *Handler) sendToDLQ(ctx context.Context, rec kafka.Record, cause error) error {
	reason := reasonFor(cause)

	headers := make([]kafka.Header, 0, len(rec.Headers)+6)
	headers = append(headers, rec.Headers...)
	headers = append(headers,
		kafka.Header{Key: "dlq.reason", Value: []byte(reason)},
		kafka.Header{Key: "dlq.error", Value: []byte(cause.Error())},
		kafka.Header{Key: "dlq.original_topic", Value: []byte(rec.Topic)},
		kafka.Header{Key: "dlq.original_partition", Value: []byte(strconv.FormatInt(int64(rec.Partition), 10))},
		kafka.Header{Key: "dlq.original_offset", Value: []byte(strconv.FormatInt(rec.Offset, 10))},
		kafka.Header{Key: "dlq.occurred_at", Value: []byte(h.clock.Now().UTC().Format(time.RFC3339))},
	)
	msg := kafka.Message{
		Topic:   h.dlqTopic,
		Key:     rec.Key,
		Value:   rec.Value,
		Headers: headers,
	}

	publish := func(ctx context.Context) error {
		if err := h.dlq.Publish(ctx, msg); err != nil {
			return fmt.Errorf("send command to dlq: %w", err)
		}

		h.count(ctx, resultDLQ)
		h.logger.ErrorContext(ctx, "command sent to dlq",
			"reason", reason,
			"error", cause,
			"topic", rec.Topic,
			"partition", rec.Partition,
			"offset", rec.Offset,
		)
		return nil
	}

	if err := publish(ctx); err != nil {
		return &kafka.RetryError{Err: err, Retry: publish}
	}
	return nil
}

func (h *Handler) count(ctx context.Context, result string) {
	h.consumed.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}

func reasonFor(err error) string {
	var (
		decodeErr     *DecodeError
		validationErr *domain.ValidationError
	)

	switch {
	case errors.As(err, &decodeErr):
		return reasonInvalidMessage
	case errors.As(err, &validationErr):
		return reasonValidation
	case errors.Is(err, domain.ErrDriverBusy):
		return reasonDriverBusy
	default:
		return reasonProcessingError
	}
}
