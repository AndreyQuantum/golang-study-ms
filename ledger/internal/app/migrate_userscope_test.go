package app

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/db"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/testdb"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/testenv"
	"github.com/AndreyQuantum/golang-study-ms/ledger/migrations"
)

// TestMigration00003KeepsDataAndRollsBack: данные, созданные до миграции, получают user_id = 0, бюджет становится
// уникальным по (user_id, category), откат возвращает прежнюю схему.
func TestMigration00003KeepsDataAndRollsBack(t *testing.T) {
	admin := testdb.Open(t)
	ctx := context.Background()
	name := fmt.Sprintf("ledger_userscope_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		testenv.SkipOrFail(t, fmt.Sprintf("нельзя создать временную базу: %v", err))
	}
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	})
	u, err := url.Parse(os.Getenv("LEDGER_TEST_DATABASE_URL"))
	require.NoError(t, err)
	u.Path = "/" + name

	pool, err := db.Open(ctx, u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, pool, migrations.FS, goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 2)
	require.NoError(t, err)
	_, err = pool.ExecContext(ctx, `INSERT INTO budgets (category, limit_amount) VALUES ('food', 10)`)
	require.NoError(t, err)
	_, err = pool.ExecContext(ctx, `INSERT INTO expenses (amount, category, date) VALUES (1, 'food', '2026-10-01')`)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 3)
	require.NoError(t, err)

	var budgetUser, expenseUser int64
	require.NoError(t, pool.QueryRowContext(ctx, `SELECT user_id FROM budgets WHERE category = 'food'`).Scan(&budgetUser))
	require.NoError(t, pool.QueryRowContext(ctx, `SELECT user_id FROM expenses`).Scan(&expenseUser))
	assert.Zero(t, budgetUser)
	assert.Zero(t, expenseUser)

	// одна категория у разных пользователей допустима, у одного - нет
	_, err = pool.ExecContext(ctx, `INSERT INTO budgets (user_id, category, limit_amount) VALUES (7, 'food', 20)`)
	require.NoError(t, err)
	_, err = pool.ExecContext(ctx, `INSERT INTO budgets (user_id, category, limit_amount) VALUES (7, 'food', 30)`)
	require.Error(t, err)

	var idx int
	require.NoError(t, pool.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pg_indexes WHERE indexname = 'expenses_user_category_date_idx'`).Scan(&idx))
	assert.Equal(t, 1, idx)

	_, err = provider.DownTo(ctx, 2)
	require.NoError(t, err)
	var cols int
	require.NoError(t, pool.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.columns WHERE column_name = 'user_id' AND table_name IN ('budgets','expenses')`).Scan(&cols))
	assert.Zero(t, cols)
	var n int
	require.NoError(t, pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM budgets WHERE category = 'food'`).Scan(&n))
	assert.Equal(t, 1, n, "после отката остаётся один бюджет на категорию")
	_, err = pool.ExecContext(ctx, `INSERT INTO budgets (category, limit_amount) VALUES ('food', 5)`)
	require.Error(t, err, "уникальность по category восстановлена")
}

// TestMigration00004AmountPositive: после миграции сумма трат строго положительна, откат возвращает amount <> 0.
func TestMigration00004AmountPositive(t *testing.T) {
	admin := testdb.Open(t)
	ctx := context.Background()
	name := fmt.Sprintf("ledger_amountpos_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		testenv.SkipOrFail(t, fmt.Sprintf("нельзя создать временную базу: %v", err))
	}
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	})
	u, err := url.Parse(os.Getenv("LEDGER_TEST_DATABASE_URL"))
	require.NoError(t, err)
	u.Path = "/" + name

	pool, err := db.Open(ctx, u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, pool, migrations.FS, goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)

	insert := func(amount string) error {
		_, err := pool.ExecContext(ctx, `INSERT INTO expenses (user_id, amount, category, date) VALUES (1, `+amount+`, 'food', '2026-10-01')`)
		return err
	}

	_, err = provider.UpTo(ctx, 3)
	require.NoError(t, err)
	require.NoError(t, insert("-5"), "до 00004 отрицательная сумма проходит")
	require.Error(t, insert("0"))
	_, err = pool.ExecContext(ctx, `DELETE FROM expenses`)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 4)
	require.NoError(t, err)
	for _, amount := range []string{"-5", "0"} {
		err = insert(amount)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expenses_amount_check", "сумма %s отвергнута именно CHECK", amount)
	}
	require.NoError(t, insert("5"))

	_, err = provider.DownTo(ctx, 3)
	require.NoError(t, err)
	require.NoError(t, insert("-5"), "откат вернул amount <> 0")
	require.Error(t, insert("0"))
}

// TestMigration00005UserRevisions: таблица ревизий создаётся и удаляется, ревизия строго положительна.
func TestMigration00005UserRevisions(t *testing.T) {
	admin := testdb.Open(t)
	ctx := context.Background()
	name := fmt.Sprintf("ledger_revisions_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		testenv.SkipOrFail(t, fmt.Sprintf("нельзя создать временную базу: %v", err))
	}
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	})
	u, err := url.Parse(os.Getenv("LEDGER_TEST_DATABASE_URL"))
	require.NoError(t, err)
	u.Path = "/" + name

	pool, err := db.Open(ctx, u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, pool, migrations.FS, goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)

	hasTable := func() bool {
		var n int
		require.NoError(t, pool.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM information_schema.tables WHERE table_name = 'user_revisions'`).Scan(&n))
		return n == 1
	}

	_, err = provider.UpTo(ctx, 4)
	require.NoError(t, err)
	assert.False(t, hasTable(), "до 00005 таблицы ревизий нет")

	_, err = provider.UpTo(ctx, 5)
	require.NoError(t, err)
	require.True(t, hasTable())
	_, err = pool.ExecContext(ctx, `INSERT INTO user_revisions (user_id, revision) VALUES (1, 1)`)
	require.NoError(t, err)
	_, err = pool.ExecContext(ctx, `INSERT INTO user_revisions (user_id, revision) VALUES (2, 0)`)
	require.Error(t, err, "CHECK revision > 0")
	_, err = pool.ExecContext(ctx, `INSERT INTO user_revisions (user_id, revision) VALUES (1, 2)`)
	require.Error(t, err, "user_id - первичный ключ")

	_, err = provider.DownTo(ctx, 4)
	require.NoError(t, err)
	assert.False(t, hasTable(), "откат 00005 удаляет таблицу")
}
