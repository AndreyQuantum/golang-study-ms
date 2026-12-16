package app

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/db"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/testdb"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/testenv"
)

// latestVersion - номер последней встроенной миграции.
const latestVersion = 5

func TestMigrateBadDatabase(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := Migrate(ctx, "postgres://x:secret@127.0.0.1:1/z?sslmode=disable")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connect to PostgreSQL")
	assert.NotContains(t, err.Error(), "secret", "пароль не попадает в ошибку")
}

func TestMigrateFromEnvUsesDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:y@127.0.0.1:1/from_env?sslmode=disable")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := MigrateFromEnv(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "from_env")
}

func TestMigrateIsIdempotent(t *testing.T) {
	pool, _ := integrationEnv(t)
	buf := captureLog(t)
	dsn := os.Getenv("LEDGER_TEST_DATABASE_URL")
	_, before := schemaSnapshot(t, pool)
	require.EqualValues(t, latestVersion, before, "тестовая БД уже мигрирована")

	for range 2 {
		require.NoError(t, Migrate(context.Background(), dsn))
	}
	tables, after := schemaSnapshot(t, pool)
	assert.EqualValues(t, latestVersion, after)
	assert.Subset(t, tables, []string{"budgets", "expenses", "goose_db_version", "user_revisions"})
	assert.Contains(t, buf.String(), "migrations: database is up to date (version 5)")
}

// TestMigrateFreshDatabase применяет миграции к новой пустой базе рядом с тестовой и удаляет её после теста.
func TestMigrateFreshDatabase(t *testing.T) {
	admin := testdb.Open(t)
	buf := captureLog(t)
	ctx := context.Background()

	name := fmt.Sprintf("ledger_migrate_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		testenv.SkipOrFail(t, fmt.Sprintf("нельзя создать временную базу: %v", err))
	}
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	})
	u, err := url.Parse(os.Getenv("LEDGER_TEST_DATABASE_URL"))
	require.NoError(t, err)
	u.Path = "/" + name
	dsn := u.String()

	require.NoError(t, Migrate(ctx, dsn))
	assert.Contains(t, buf.String(), "migrations: applied 5, version 5")
	require.NoError(t, Migrate(ctx, dsn), "повторный запуск ничего не делает")

	fresh, err := db.Open(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = fresh.Close() })
	tables, version := schemaSnapshot(t, fresh)
	assert.EqualValues(t, latestVersion, version)
	assert.Equal(t, []string{"budgets", "expenses", "goose_db_version", "user_revisions"}, tables)
	assertSchemaWorks(t, fresh)
}

func assertSchemaWorks(t *testing.T, pool *sql.DB) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.ExecContext(ctx, `INSERT INTO budgets (user_id, category, limit_amount) VALUES (1, 'food', 10)`)
	require.NoError(t, err)
	_, err = pool.ExecContext(ctx, `INSERT INTO expenses (user_id, amount, category, date) VALUES (1, 1, 'food', '2026-10-01')`)
	require.NoError(t, err)
	_, err = pool.ExecContext(ctx, `INSERT INTO budgets (user_id, category, limit_amount) VALUES (1, 'bad', 0)`)
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "check"), "CHECK limit_amount > 0 из миграции на месте: %v", err)
	for _, amount := range []string{"0", "-1"} {
		_, err = pool.ExecContext(ctx, `INSERT INTO expenses (user_id, amount, category, date) VALUES (1, `+amount+`, 'food', '2026-10-01')`)
		require.Error(t, err, "CHECK amount > 0 из миграции 00004: сумма %s", amount)
		assert.Contains(t, err.Error(), "expenses_amount_check", "сумма %s отвергнута именно CHECK", amount)
	}
}
