package grpcconv

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

func ptr(v float64) *float64 { return &v }

var day = time.Date(2025, 9, 10, 0, 0, 0, 0, time.UTC)

func TestDateToString(t *testing.T) {
	tests := []struct {
		name string
		in   time.Time
		want string
	}{
		{"zero", time.Time{}, ""},
		{"utc midnight", day, "2025-09-10"},
		// как dayUTC в сервисе: дата берётся в UTC
		{"other zone", time.Date(2025, 9, 10, 1, 0, 0, 0, time.FixedZone("UTC+3", 3*3600)), "2025-09-09"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, DateToString(tt.in))
		})
	}
}

func TestDateFromString(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    time.Time
		wantErr string
	}{
		{"empty is zero", "", time.Time{}, ""},
		{"valid", "2025-09-10", day, ""},
		{"bad format", "10.09.2025", time.Time{}, "date must be in YYYY-MM-DD format"},
		{"bad day", "2025-02-30", time.Time{}, "date must be in YYYY-MM-DD format"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DateFromString("date", tt.in)
			if tt.wantErr != "" {
				var ve *domain.ValidationError
				require.ErrorAs(t, err, &ve)
				assert.Equal(t, "date", ve.Field)
				assert.Equal(t, tt.wantErr, ve.Message)
				return
			}
			require.NoError(t, err)
			assert.True(t, tt.want.Equal(got))
			assert.Equal(t, time.UTC, got.Location())
		})
	}
}

func TestTransactionRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		tx   domain.Transaction
	}{
		{"full", domain.Transaction{ID: 7, Amount: 450.5, Category: "еда", Description: "ланч", Date: day}},
		{"no date", domain.Transaction{Amount: 1, Category: "x"}},
		{"no description", domain.Transaction{ID: 1, Amount: 0.01, Category: "такси", Date: day}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := TransactionFromProto(TransactionToProto(tt.tx))
			require.NoError(t, err)
			assert.Equal(t, tt.tx, got)
		})
	}

	t.Run("nil message is zero transaction", func(t *testing.T) {
		got, err := TransactionFromProto(nil)
		require.NoError(t, err)
		assert.Equal(t, domain.Transaction{}, got)
	})
	t.Run("bad date", func(t *testing.T) {
		_, err := TransactionFromProto(&ledgerv1.Transaction{Amount: 1, Category: "x", Date: "01.10.2026"})
		var ve *domain.ValidationError
		require.ErrorAs(t, err, &ve)
		assert.Equal(t, "date", ve.Field)
	})
}

func TestBudgetRoundTrip(t *testing.T) {
	for _, b := range []domain.Budget{{Category: "еда", Limit: 500}, {}} {
		assert.Equal(t, b, BudgetFromProto(BudgetToProto(b)))
	}
	assert.Equal(t, domain.Budget{}, BudgetFromProto(nil))
}

func TestReportRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		r    domain.ReportSummary
	}{
		{"with budget and percent", domain.ReportSummary{From: "2025-09-01", To: "2025-09-30", Total: 460, Categories: []domain.CategoryTotal{
			{Category: "еда", Total: 450, Budget: ptr(500), PercentOfBudget: ptr(90)},
			{Category: "кино", Total: 0, Budget: ptr(100), PercentOfBudget: ptr(0)},
			{Category: "такси", Total: 10},
		}}},
		{"empty categories", domain.ReportSummary{From: "2025-09-01", To: "2025-09-30", Categories: []domain.CategoryTotal{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.r, ReportFromProto(ReportToProto(tt.r)))
		})
	}
	t.Run("nil categories become empty slice", func(t *testing.T) {
		got := ReportFromProto(&ledgerv1.GetReportSummaryResponse{From: "a", To: "b"})
		assert.NotNil(t, got.Categories)
		assert.Empty(t, got.Categories)
	})
}

func TestImportErrorToProto(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		want    *ledgerv1.ImportError
		wantLog bool
	}{
		{"validation", &domain.ValidationError{Field: "amount", Message: "amount must be positive"},
			&ledgerv1.ImportError{Index: 3, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_VALIDATION, Field: "amount", Message: "amount must be positive"}, false},
		{"budget exceeded wrapped", fmt.Errorf("%w: category %q", domain.ErrBudgetExceeded, "еда"),
			&ledgerv1.ImportError{Index: 3, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_BUDGET_EXCEEDED, Message: "budget exceeded"}, false},
		{"other hides details", errors.New("pg: connection reset"),
			&ledgerv1.ImportError{Index: 3, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_OTHER, Message: "internal error"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logged []string
			logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
			got := ImportErrorToProto(domain.ImportError{Index: 3, Err: tt.err}, logf)
			assert.Equal(t, tt.want.String(), got.String())
			if tt.wantLog {
				require.Len(t, logged, 1)
				assert.Contains(t, logged[0], "pg: connection reset")
			} else {
				assert.Empty(t, logged)
			}
		})
	}
}

func TestImportErrorFromProto(t *testing.T) {
	tests := []struct {
		name  string
		in    *ledgerv1.ImportError
		check func(t *testing.T, err error)
	}{
		{"validation", &ledgerv1.ImportError{Index: 2, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_VALIDATION, Field: "date", Message: "date must be in YYYY-MM-DD format"},
			func(t *testing.T, err error) {
				var ve *domain.ValidationError
				require.ErrorAs(t, err, &ve)
				assert.Equal(t, domain.ValidationError{Field: "date", Message: "date must be in YYYY-MM-DD format"}, *ve)
			}},
		{"budget exceeded", &ledgerv1.ImportError{Index: 2, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_BUDGET_EXCEEDED, Message: "budget exceeded"},
			func(t *testing.T, err error) { assert.ErrorIs(t, err, domain.ErrBudgetExceeded) }},
		{"other", &ledgerv1.ImportError{Index: 2, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_OTHER, Message: "internal error"},
			func(t *testing.T, err error) {
				assert.EqualError(t, err, "internal error")
				assert.NotErrorIs(t, err, domain.ErrBudgetExceeded)
			}},
		{"unspecified is other", &ledgerv1.ImportError{Index: 2, Message: "boom"},
			func(t *testing.T, err error) { assert.EqualError(t, err, "boom") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ImportErrorFromProto(tt.in)
			assert.Equal(t, 2, got.Index)
			tt.check(t, got.Err)
		})
	}
}

func TestSummaryRoundTrip(t *testing.T) {
	in := domain.ImportSummary{Accepted: 2, Rejected: 2, Errors: []domain.ImportError{
		{Index: 1, Err: &domain.ValidationError{Field: "amount", Message: "amount must be positive"}},
		{Index: 4, Err: domain.ErrBudgetExceeded},
	}}
	pb := SummaryToProto(in, func(string, ...any) {})
	assert.Equal(t, int64(2), pb.GetAccepted())
	assert.Equal(t, int64(2), pb.GetRejected())
	assert.False(t, pb.GetInterrupted())

	out := SummaryFromProto(pb)
	assert.Equal(t, in, out)

	t.Run("nil and empty errors give empty slice", func(t *testing.T) {
		for _, s := range []*ledgerv1.ImportSummary{nil, {}} {
			got := SummaryFromProto(s)
			assert.NotNil(t, got.Errors)
			assert.Empty(t, got.Errors)
		}
		assert.NotNil(t, SummaryToProto(domain.ImportSummary{}, nil))
	})
}
