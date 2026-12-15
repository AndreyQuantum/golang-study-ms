// Package redistest - общие помощники тестов на настоящем Redis (LEDGER_TEST_REDIS_ADDR).
// Пакеты тестируются параллельно, а CLIENT PAUSE замораживает весь сервер, поэтому тесты на настоящем Redis
// берут общий файловый замок и идут по очереди.
package redistest

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// DB - номер базы Redis, которую тесты чистят (FLUSHDB только её).
const DB = 14

const (
	lockWait  = 60 * time.Second
	staleLock = 30 * time.Second // замок старше считается брошенным упавшим тестом
)

// Addr возвращает адрес Redis из LEDGER_TEST_REDIS_ADDR или пропускает тест, если переменная не задана.
// Тест получает замок на всё время работы: параллельные пакеты не мешают друг другу паузой сервера.
func Addr(t *testing.T) string {
	t.Helper()
	addr := os.Getenv("LEDGER_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("LEDGER_TEST_REDIS_ADDR не задан: тесты на настоящем Redis пропущены")
	}
	lock(t)
	return addr
}

func lock(t *testing.T) {
	t.Helper()
	path := filepath.Join(os.TempDir(), "ledger-test-redis.lock")
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			t.Cleanup(func() { _ = os.Remove(path) })
			return
		}
		if !errors.Is(err, os.ErrExist) {
			t.Fatalf("замок Redis-тестов: %v", err)
		}
		if st, serr := os.Stat(path); serr == nil && time.Since(st.ModTime()) > staleLock {
			_ = os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			t.Fatalf("замок Redis-тестов не освободился за %v", lockWait)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
