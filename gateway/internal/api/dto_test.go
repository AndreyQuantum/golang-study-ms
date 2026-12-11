package api

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
)

func TestCreateTransactionRequestToDomain(t *testing.T) {
	t.Parallel()

	t.Run("ok", func(t *testing.T) {
		t.Parallel()
		got, err := CreateTransactionRequest{Amount: 10, Category: "  еда ", Description: "d", Date: "2025-09-10"}.ToDomain()
		require.NoError(t, err)
		assert.Equal(t, "еда", got.Category)
		assert.Equal(t, 10.0, got.Amount)
		assert.Equal(t, "d", got.Description)
		assert.True(t, got.Date.Equal(time.Date(2025, 9, 10, 0, 0, 0, 0, time.UTC)))
	})

	t.Run("empty date", func(t *testing.T) {
		t.Parallel()
		got, err := CreateTransactionRequest{Amount: 1, Category: "a"}.ToDomain()
		require.NoError(t, err)
		assert.True(t, got.Date.IsZero())
	})

	t.Run("bad date", func(t *testing.T) {
		t.Parallel()
		_, err := CreateTransactionRequest{Amount: 1, Category: "a", Date: "2025/09/10"}.ToDomain()
		var ve *ledger.ValidationError
		require.True(t, errors.As(err, &ve))
		assert.Equal(t, "date", ve.Field)
		assert.Equal(t, "date must be in YYYY-MM-DD format", ve.Message)
	})
}

func TestTransactionResponses(t *testing.T) {
	t.Parallel()
	tx := ledger.Transaction{ID: 3, Amount: 12.5, Category: "a", Description: "d", Date: time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)}
	assert.Equal(t, TransactionResponse{ID: 3, Amount: 12.5, Category: "a", Description: "d", Date: "2026-01-02"}, NewTransactionResponse(tx))

	empty := NewTransactionResponses(nil)
	assert.NotNil(t, empty)
	assert.Empty(t, empty)
	assert.Len(t, NewTransactionResponses([]ledger.Transaction{tx, tx}), 2)
}

func TestBudgetDTO(t *testing.T) {
	t.Parallel()
	b := CreateBudgetRequest{Category: " еда ", Limit: 100}.ToDomain()
	assert.Equal(t, ledger.Budget{Category: "еда", Limit: 100}, b)
	assert.Equal(t, BudgetResponse{Category: "еда", Limit: 100}, NewBudgetResponse(b))

	empty := NewBudgetResponses(nil)
	assert.NotNil(t, empty)
	assert.Empty(t, empty)
	assert.Len(t, NewBudgetResponses([]ledger.Budget{b}), 1)
}

func TestNewReportSummaryResponse(t *testing.T) {
	t.Parallel()
	got := NewReportSummaryResponse(ledger.ReportSummary{
		From:       "2026-10-01",
		To:         "2026-10-31",
		Total:      12.5,
		Categories: []ledger.CategoryTotal{{Category: "a", Total: 12.5}},
	})
	assert.Equal(t, ReportSummaryResponse{
		From:       "2026-10-01",
		To:         "2026-10-31",
		Total:      12.5,
		Categories: []CategoryTotalResponse{{Category: "a", Total: 12.5}},
	}, got)

	empty := NewReportSummaryResponse(ledger.ReportSummary{})
	assert.NotNil(t, empty.Categories)
	assert.Empty(t, empty.Categories)
}

func ptr(v float64) *float64 { return &v }

func TestNewReportSummaryResponseBudgetFields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   ledger.CategoryTotal
		want string
	}{
		{"with budget", ledger.CategoryTotal{Category: "еда", Total: 450, Budget: ptr(500), PercentOfBudget: ptr(90)},
			`{"category":"еда","total":450,"budget":500,"percent_of_budget":90}`},
		{"budget without spending keeps zeros", ledger.CategoryTotal{Category: "кино", Total: 0, Budget: ptr(100), PercentOfBudget: ptr(0)},
			`{"category":"кино","total":0,"budget":100,"percent_of_budget":0}`},
		{"over budget", ledger.CategoryTotal{Category: "такси", Total: 150, Budget: ptr(100), PercentOfBudget: ptr(150)},
			`{"category":"такси","total":150,"budget":100,"percent_of_budget":150}`},
		{"no budget omits fields", ledger.CategoryTotal{Category: "такси", Total: 10},
			`{"category":"такси","total":10}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := NewReportSummaryResponse(ledger.ReportSummary{Categories: []ledger.CategoryTotal{tt.in}})
			require.Len(t, got.Categories, 1)
			b, err := json.Marshal(got.Categories[0])
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(b))
		})
	}
}

func TestNewReportSummaryResponseDoesNotAliasLedgerValues(t *testing.T) {
	t.Parallel()
	budget, pct := 500.0, 90.0
	got := NewReportSummaryResponse(ledger.ReportSummary{Categories: []ledger.CategoryTotal{
		{Category: "еда", Total: 450, Budget: &budget, PercentOfBudget: &pct}}})
	budget, pct = 1, 1
	assert.Equal(t, 500.0, *got.Categories[0].Budget)
	assert.Equal(t, 90.0, *got.Categories[0].PercentOfBudget)
}

// Форма отчёта из контракта итогового проекта.
func TestReportSummaryResponseContractJSON(t *testing.T) {
	t.Parallel()
	got := NewReportSummaryResponse(ledger.ReportSummary{From: "2025-09-01", To: "2025-09-30", Total: 460,
		Categories: []ledger.CategoryTotal{
			{Category: "еда", Total: 450, Budget: ptr(500), PercentOfBudget: ptr(90)},
			{Category: "такси", Total: 10},
		}})
	b, err := json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, `{"from":"2025-09-01","to":"2025-09-30","total":460,"categories":[
		{"category":"еда","total":450,"budget":500,"percent_of_budget":90},{"category":"такси","total":10}]}`, string(b))
}
