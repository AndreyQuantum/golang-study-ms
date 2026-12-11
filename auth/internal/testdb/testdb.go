// Package testdb - хелперы интеграционных тестов с PostgreSQL. Импортируется только из _test.go файлов.
//
// Пакеты с БД-тестами запускаются go test параллельно, а каждый из них очищает таблицу users и проверяет
// точное состояние. Поэтому Main держит advisory-lock на весь прогон пакета: БД-пакеты идут строго по очереди.
// Ключ блокировки отличается от ключа ledger: тесты двух модулей не ждут друг друга.
package testdb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/db"
)

const (
	// EnvURL - DSN тестовой базы с применёнными миграциями auth.
	EnvURL  = "AUTH_TEST_DATABASE_URL"
	lockKey = 0x61757468 // "auth"
)

// Main - тело TestMain для пакетов с БД-тестами. Без AUTH_TEST_DATABASE_URL просто запускает тесты.
func Main(m *testing.M) {
	dsn := os.Getenv(EnvURL)
	if dsn == "" {
		os.Exit(m.Run())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		cancel()
		fmt.Fprintf(os.Stderr, "testdb: %v\n", err)
		os.Exit(1)
	}
	conn, err := pool.Conn(ctx)
	if err == nil {
		_, err = conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, lockKey)
	}
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "testdb: advisory lock: %v\n", err)
		os.Exit(1)
	}

	code := m.Run()

	_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, lockKey)
	_ = conn.Close()
	_ = pool.Close()
	os.Exit(code)
}

// DSN возвращает DSN тестовой базы или пропускает тест, если AUTH_TEST_DATABASE_URL не задана.
func DSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv(EnvURL)
	if dsn == "" {
		t.Skip(EnvURL + " is not set")
	}
	return dsn
}

// Open возвращает пул к тестовой БД с пустой таблицей users. Без AUTH_TEST_DATABASE_URL пропускает тест.
func Open(t *testing.T) *sql.DB {
	t.Helper()
	dsn := DSN(t)
	pool, err := db.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if _, err := pool.ExecContext(context.Background(), `TRUNCATE users RESTART IDENTITY`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return pool
}
