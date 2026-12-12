package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/memory"
)

func TestUserIDMustBePositive(t *testing.T) {
	ctx := context.Background()
	svc := newService()
	tx := domain.Transaction{Amount: 1, Category: "food", Date: day(10, 1)}
	csvData := []byte("date,category,amount\n2026-10-01,food,1\n")

	for _, userID := range []int64{0, -1} {
		ops := map[string]func() error{
			"SetBudget":   func() error { return svc.SetBudget(ctx, userID, domain.Budget{Category: "food", Limit: 1}) },
			"ListBudgets": func() error { _, err := svc.ListBudgets(ctx, userID); return err },
			"AddTx":       func() error { _, err := svc.AddTransaction(ctx, userID, tx); return err },
			"ListTx":      func() error { _, err := svc.ListTransactions(ctx, userID); return err },
			"Report":      func() error { _, err := svc.GetReportSummary(ctx, userID, day(10, 1), day(10, 31)); return err },
			"Import":      func() error { _, err := svc.ImportTransactions(ctx, userID, []domain.Transaction{tx}, 1); return err },
			"ExportCSV":   func() error { _, err := svc.ExportTransactionsCSV(ctx, userID); return err },
			"ImportCSV":   func() error { _, err := svc.ImportTransactionsCSV(ctx, userID, csvData, 1); return err },
			"CachedReport": func() error {
				_, err := NewCached(svc, newFakeCache()).GetReportSummary(ctx, userID, day(10, 1), day(10, 31))
				return err
			},
			"CachedBudget": func() error { _, err := NewCached(svc, newFakeCache()).ListBudgets(ctx, userID); return err },
		}
		for name, op := range ops {
			var ve *domain.ValidationError
			require.ErrorAs(t, op(), &ve, "%s userID=%d", name, userID)
			assert.Equal(t, "user_id", ve.Field, name)
		}
	}
}

func TestServiceIsolatesUsers(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	svc := New(st.Repos(), st)

	require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))
	_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 60, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)

	t.Run("B does not see A", func(t *testing.T) {
		txs, err := svc.ListTransactions(ctx, otherUser)
		require.NoError(t, err)
		assert.Empty(t, txs)
		budgets, err := svc.ListBudgets(ctx, otherUser)
		require.NoError(t, err)
		assert.Empty(t, budgets)
		report, err := svc.GetReportSummary(ctx, otherUser, day(10, 1), day(10, 31))
		require.NoError(t, err)
		assert.Empty(t, report.Categories)
		assert.Zero(t, report.Total)
		csv, err := svc.ExportTransactionsCSV(ctx, otherUser)
		require.NoError(t, err)
		assert.NotContains(t, string(csv), "food")
	})

	t.Run("B budget does not limit A and A spending does not count against B", func(t *testing.T) {
		// у B нет бюджета food: его трата 500 проходит, хотя лимит A - 100
		_, err := svc.AddTransaction(ctx, otherUser, domain.Transaction{Amount: 500, Category: "food", Date: day(10, 2)})
		require.NoError(t, err)
		// B ставит свой лимит 600: 500 уже потрачено, 100 ещё проходит, 101 - нет
		require.NoError(t, svc.SetBudget(ctx, otherUser, domain.Budget{Category: "food", Limit: 600}))
		_, err = svc.AddTransaction(ctx, otherUser, domain.Transaction{Amount: 101, Category: "food", Date: day(10, 3)})
		assert.ErrorIs(t, err, domain.ErrBudgetExceeded)
		_, err = svc.AddTransaction(ctx, otherUser, domain.Transaction{Amount: 100, Category: "food", Date: day(10, 3)})
		require.NoError(t, err)
		// у A лимит и остаток прежние: 60 потрачено из 100
		_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 41, Category: "food", Date: day(10, 4)})
		assert.ErrorIs(t, err, domain.ErrBudgetExceeded)
		_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 40, Category: "food", Date: day(10, 4)})
		require.NoError(t, err)

		budgetsA, err := svc.ListBudgets(ctx, testUser)
		require.NoError(t, err)
		require.Len(t, budgetsA, 1)
		assert.Equal(t, 100.0, budgetsA[0].Limit)
	})

	t.Run("reports are per user", func(t *testing.T) {
		a, err := svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
		require.NoError(t, err)
		assert.InDelta(t, 100.0, a.Total, 1e-9)
		b, err := svc.GetReportSummary(ctx, otherUser, day(10, 1), day(10, 31))
		require.NoError(t, err)
		assert.InDelta(t, 600.0, b.Total, 1e-9)
	})

	t.Run("import goes to the caller only", func(t *testing.T) {
		sum, err := svc.ImportTransactions(ctx, otherUser, []domain.Transaction{{Amount: 1, Category: "taxi", Date: day(10, 5)}}, 1)
		require.NoError(t, err)
		assert.Equal(t, 1, sum.Accepted)
		a, err := svc.ListTransactions(ctx, testUser)
		require.NoError(t, err)
		for _, tx := range a {
			assert.NotEqual(t, "taxi", tx.Category)
			assert.Equal(t, testUser, tx.UserID)
		}
	})
}

func TestCachedIsolatesUsers(t *testing.T) {
	captureLog(t)
	ctx := context.Background()
	fc := newFakeCache()
	inner := &countingService{Service: newService()}
	svc := NewCached(inner, fc)

	require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))
	_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 10, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)
	_, err = svc.AddTransaction(ctx, otherUser, domain.Transaction{Amount: 7, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)

	// отчёты и бюджеты кешируются раздельно: ключ содержит пользователя
	a, err := svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	b, err := svc.GetReportSummary(ctx, otherUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	assert.InDelta(t, 10.0, a.Total, 1e-9)
	assert.InDelta(t, 7.0, b.Total, 1e-9)
	assert.True(t, fc.has("report:summary:1:2026-10-01:2026-10-31"))
	assert.True(t, fc.has("report:summary:2:2026-10-01:2026-10-31"))

	budgetsB, err := svc.ListBudgets(ctx, otherUser)
	require.NoError(t, err)
	assert.Empty(t, budgetsB, "бюджет A не попадает в кеш B")
	assert.True(t, fc.has("budgets:2"))

	// запись пользователя A сбрасывает только его отчёты
	_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 1, Category: "food", Date: day(10, 2)})
	require.NoError(t, err)
	assert.False(t, fc.has("report:summary:1:2026-10-01:2026-10-31"))
	assert.True(t, fc.has("report:summary:2:2026-10-01:2026-10-31"), "отчёт B остался в кеше")
	calls := fc.prefixCalls()
	assert.Equal(t, "report:summary:1:", calls[len(calls)-1])
}

func TestCachedUserPrefixesDoNotOverlap(t *testing.T) {
	// report:summary:1: не является префиксом ключей пользователя 12
	assert.False(t, hasPrefix(reportKey(12, day(10, 1), day(10, 2)), userReportPrefix(1)))
	assert.True(t, hasPrefix(reportKey(1, day(10, 1), day(10, 2)), userReportPrefix(1)))
}

func hasPrefix(s, prefix string) bool { return len(s) >= len(prefix) && s[:len(prefix)] == prefix }
