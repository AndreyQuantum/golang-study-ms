package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgertest"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "budgets.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestSeedBudgets(t *testing.T) {
	ctx := context.Background()

	t.Run("valid file", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		path := writeFile(t, `[{"category":"food","limit":100},{"category":"transport","limit":50}]`)
		require.NoError(t, seedBudgets(ctx, svc, path))

		got, err := svc.ListBudgets(ctx, testUser)
		require.NoError(t, err)
		assert.Equal(t, []ledger.Budget{{UserID: demoUserID, Category: "food", Limit: 100}, {UserID: demoUserID, Category: "transport", Limit: 50}}, got)
	})

	t.Run("invalid budget", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		err := seedBudgets(ctx, svc, writeFile(t, `[{"category":"food","limit":-1}]`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "budget #0")
		got, _ := svc.ListBudgets(ctx, testUser)
		assert.Empty(t, got)
	})

	t.Run("missing file", func(t *testing.T) {
		err := seedBudgets(ctx, ledgertest.NewInMemory(), filepath.Join(t.TempDir(), "nope.json"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "open budgets file")
	})
}

func TestRunDemo(t *testing.T) {
	ctx := context.Background()
	svc := ledgertest.NewInMemory()
	path := writeFile(t, `[{"category":"food","limit":5000}]`)

	require.NoError(t, run(ctx, svc, path, true))

	txs, err := svc.ListTransactions(ctx, testUser)
	require.NoError(t, err)
	assert.Len(t, txs, 2, "в демо проходят только транзакции в пределах лимита и без бюджета")
}

func TestRunWithBadSeed(t *testing.T) {
	err := run(context.Background(), ledgertest.NewInMemory(), filepath.Join(t.TempDir(), "nope.json"), false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "seed budgets")
}

// testUser - пользователь, от имени которого тесты вызывают сервис.
const testUser = defaultDemoUserID

// Демо по умолчанию не должно писать в данные первых зарегистрированных пользователей стенда.
func TestDefaultDemoUserIsolated(t *testing.T) {
	assert.Greater(t, defaultDemoUserID, int64(1000))
	assert.Equal(t, defaultDemoUserID, demoUserID)
}
