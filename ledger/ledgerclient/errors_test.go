package ledgerclient

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
)

func invalidArgument(t *testing.T, field, msg string) error {
	t.Helper()
	st, err := status.New(codes.InvalidArgument, msg).WithDetails(&errdetails.BadRequest{
		FieldViolations: []*errdetails.BadRequest_FieldViolation{{Field: field, Description: msg}},
	})
	require.NoError(t, err)
	return st.Err()
}

func TestFromStatus(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name  string
		ctx   context.Context
		err   error
		check func(t *testing.T, err error)
	}{
		{"validation with field", context.Background(), invalidArgument(t, "amount", "amount must be positive"),
			func(t *testing.T, err error) {
				var ve *ledger.ValidationError
				require.ErrorAs(t, err, &ve)
				assert.Equal(t, ledger.ValidationError{Field: "amount", Message: "amount must be positive"}, *ve)
				assert.EqualError(t, err, "amount must be positive", "текст ошибки - как у сервиса, его отдаёт gateway")
			}},
		{"validation without details", context.Background(), status.Error(codes.InvalidArgument, "bad input"),
			func(t *testing.T, err error) {
				var ve *ledger.ValidationError
				require.ErrorAs(t, err, &ve)
				assert.Equal(t, ledger.ValidationError{Message: "bad input"}, *ve)
			}},
		{"budget exceeded", context.Background(), status.Error(codes.FailedPrecondition, "budget exceeded"),
			func(t *testing.T, err error) { assert.ErrorIs(t, err, ledger.ErrBudgetExceeded) }},
		{"deadline", context.Background(), status.Error(codes.DeadlineExceeded, "context deadline exceeded"),
			func(t *testing.T, err error) { assert.ErrorIs(t, err, context.DeadlineExceeded) }},
		{"canceled", context.Background(), status.Error(codes.Canceled, "context canceled"),
			func(t *testing.T, err error) { assert.ErrorIs(t, err, context.Canceled) }},
		{"unavailable", context.Background(), status.Error(codes.Unavailable, "connection refused"),
			func(t *testing.T, err error) {
				assert.ErrorIs(t, err, ErrUnavailable)
				assert.Equal(t, codes.Unavailable, status.Code(err), "исходный статус сохраняется")
				assert.Contains(t, err.Error(), "connection refused")
			}},
		{"resource exhausted", context.Background(), status.Error(codes.ResourceExhausted, "grpc: received message larger than max"),
			func(t *testing.T, err error) {
				assert.ErrorIs(t, err, ErrMessageTooLarge)
				assert.NotErrorIs(t, err, ErrUnavailable)
				assert.Equal(t, codes.ResourceExhausted, status.Code(err), "исходный статус сохраняется")
			}},
		{"internal", context.Background(), status.Error(codes.Internal, "internal error"),
			func(t *testing.T, err error) {
				assert.Equal(t, codes.Internal, status.Code(err))
				assert.NotErrorIs(t, err, ErrUnavailable)
				assert.NotErrorIs(t, err, ledger.ErrBudgetExceeded)
				assert.NotErrorIs(t, err, context.DeadlineExceeded)
			}},
		{"not a status, ctx canceled", canceledCtx, errors.New("transport is closing"),
			func(t *testing.T, err error) { assert.ErrorIs(t, err, context.Canceled) }},
		{"unknown status, ctx canceled", canceledCtx, status.Error(codes.Unknown, "stream reset"),
			func(t *testing.T, err error) { assert.ErrorIs(t, err, context.Canceled) }},
		{"not a status", context.Background(), errors.New("boom"),
			func(t *testing.T, err error) { assert.ErrorContains(t, err, "boom") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := fromStatus(tt.ctx, tt.err)
			require.Error(t, got)
			tt.check(t, got)
		})
	}
}

func TestSoftTimeoutMs(t *testing.T) {
	tests := []struct {
		name      string
		remaining time.Duration // 0 - без дедлайна
		min, max  int64
	}{
		{"no deadline", 0, 0, 0},
		{"2s - 10%", 2 * time.Second, 1790, 1800},
		{"100ms - 10%", 100 * time.Millisecond, 80, 90},
		{"not less than 20ms", 15 * time.Millisecond, 20, 20},
		{"expired", -time.Second, 20, 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			if tt.remaining != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.remaining)
				defer cancel()
			}
			got := softTimeoutMs(ctx)
			assert.GreaterOrEqual(t, got, tt.min)
			assert.LessOrEqual(t, got, tt.max)
		})
	}
}
