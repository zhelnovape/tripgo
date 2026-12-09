package grpcerror_test

import (
	"context"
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
