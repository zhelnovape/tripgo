package grpcerror_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/zhelnovape/template/internal/grpc/grpcerror"
	"github.com/zhelnovape/template/internal/grpc/grpctest"
)

func TestCode(t *testing.T) {
	t.Parallel()

	for _, tc := range grpctest.ErrorCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.Code, grpcerror.Code(tc.Err))
			assert.Equal(t, tc.Code, status.Code(grpcerror.Status(tc.Err)))
		})
	}
}

func TestStatus_HidesInternalDetails(t *testing.T) {
	t.Parallel()

	for _, tc := range grpctest.ErrorCases() {
		if tc.Code != codes.Internal {
			continue
		}

		st := status.Convert(grpcerror.Status(tc.Err))
		require.Equal(t, codes.Internal, st.Code())
		assert.NotContains(t, st.Message(), tc.Err.Error())
	}
}

func TestWrite(t *testing.T) {
	t.Parallel()

	for _, tc := range grpctest.ErrorCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			err := grpcerror.Write(context.Background(), slog.New(slog.DiscardHandler), tc.Err)
			grpctest.RequireCode(t, err, tc.Code)
		})
	}
}

func TestWrite_DoesNotLogContextErrors(t *testing.T) {
	t.Parallel()

	for _, err := range []error{context.Canceled, context.DeadlineExceeded} {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))

		grpcerror.Write(context.Background(), logger, fmt.Errorf("query: %w", err))

		assert.Empty(t, buf.String(), err.Error())
	}
}

func TestWrite_LogsInternalErrors(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	grpcerror.Write(context.Background(), logger, errors.New("connection refused"))

	assert.Contains(t, buf.String(), "connection refused")
}
