package ledgertest_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgertest"
)

var testDate = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func TestNewInMemory(t *testing.T) {
	svc := ledgertest.NewInMemory()
	ctx := context.Background()

	require.NoError(t, svc.SetBudget(ctx, ledger.Budget{Category: "food", Limit: 100}))
	_, err := svc.AddTransaction(ctx, ledger.Transaction{Amount: 60, Category: "food", Date: testDate})
	require.NoError(t, err)
	_, err = svc.AddTransaction(ctx, ledger.Transaction{Amount: 50, Category: "food", Date: testDate})
	assert.ErrorIs(t, err, ledger.ErrBudgetExceeded)

	budgets, err := svc.ListBudgets(ctx)
	require.NoError(t, err)
	assert.Equal(t, []ledger.Budget{{Category: "food", Limit: 100}}, budgets)
	txs, err := svc.ListTransactions(ctx)
	require.NoError(t, err)
	assert.Len(t, txs, 1)
}

func TestNewInMemoryIsolated(t *testing.T) {
	a, b := ledgertest.NewInMemory(), ledgertest.NewInMemory()
	require.NoError(t, a.SetBudget(context.Background(), ledger.Budget{Category: "x", Limit: 1}))
	got, err := b.ListBudgets(context.Background())
	require.NoError(t, err)
	assert.Empty(t, got)
}
