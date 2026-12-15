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
	"strconv"
	"testing"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/db"
)

const (
	// EnvURL - DSN тестовой базы с применёнными миграциями auth.
	EnvURL = "AUTH_TEST_DATABASE_URL"
	// EnvRequire - строгий режим: при AUTH_TEST_REQUIRE_INTEGRATION=1 отсутствие DSN - ошибка, а не пропуск теста.
	// В CI пропуск опасен: забытая переменная дала бы зелёный прогон без проверок БД.
	EnvRequire = "AUTH_TEST_REQUIRE_INTEGRATION"
	lockKey    = 0x61757468 // "auth"
)

// Main - тело TestMain для пакетов с БД-тестами. Без AUTH_TEST_DATABASE_URL просто запускает тесты (БД-тесты пропустятся), а в строгом режиме завершается с ошибкой.
func Main(m *testing.M) {
	dsn := os.Getenv(EnvURL)
	if dsn == "" {
		if Strict() {
			fmt.Fprintf(os.Stderr, "testdb: %s не задана, а строгий режим %s включён: тесты нельзя пропускать\n", EnvURL, EnvRequire)
			os.Exit(1)
		}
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

// Strict сообщает, включён ли строгий режим (AUTH_TEST_REQUIRE_INTEGRATION=1 или true).
func Strict() bool {
	v, err := strconv.ParseBool(os.Getenv(EnvRequire))
	return err == nil && v
}

// DSN возвращает DSN тестовой базы. Если AUTH_TEST_DATABASE_URL не задана, тест пропускается, а в строгом режиме проваливается.
func DSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv(EnvURL)
	if dsn == "" {
		if Strict() {
			t.Fatalf("%s не задана (строгий режим %s: тест нельзя пропускать)", EnvURL, EnvRequire)
		}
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
