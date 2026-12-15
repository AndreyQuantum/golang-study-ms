// Package redistest - общие помощники тестов на настоящем Redis (LEDGER_TEST_REDIS_ADDR).
// Пакеты тестируются параллельно, а CLIENT PAUSE замораживает весь сервер, поэтому тесты на настоящем Redis
// берут общий файловый замок и идут по очереди.
package redistest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/testenv"
)

// DB - номер базы Redis, которую тесты чистят (FLUSHDB только её).
const DB = 14

const (
	lockWait  = 60 * time.Second
	staleLock = 30 * time.Second // замок старше считается брошенным упавшим тестом
)

// Addr возвращает адрес Redis из LEDGER_TEST_REDIS_ADDR или пропускает тест, если переменная не задана (в строгом режиме - проваливает).
// Тест получает замок на всё время работы: параллельные пакеты не мешают друг другу паузой сервера.
func Addr(t *testing.T) string {
	t.Helper()
	addr := testenv.Env(t, "LEDGER_TEST_REDIS_ADDR")
	lock(t)
	return addr
}

// adminReadTimeout - ReadTimeout клиента управления: больше любой паузы, которую берут тесты (до 3 секунд).
const adminReadTimeout = 10 * time.Second

// Admin возвращает клиента для управления сервером (FLUSHDB, CLIENT PAUSE, проверки). Таймауты у него длинные,
// в отличие от клиента кеша. Redis 7.4 при CLIENT PAUSE ALL задерживает и CLIENT UNPAUSE, поэтому снять паузу досрочно
// нельзя: после неё нужно ждать её конец (Pause).
func Admin(t *testing.T, addr string) *redis.Client {
	t.Helper()
	admin := redis.NewClient(&redis.Options{Addr: addr, DB: DB, ReadTimeout: adminReadTimeout, WriteTimeout: adminReadTimeout})
	t.Cleanup(func() { _ = admin.Close() })
	return admin
}

// Pause замораживает сервер на d (CLIENT PAUSE ALL) и возвращает момент конца паузы. Досрочно её не снять:
// в t.Cleanup тест ждёт конец паузы, чтобы следующие тесты и FLUSHDB не упёрлись в замороженный Redis.
func Pause(t *testing.T, admin *redis.Client, d time.Duration) (end time.Time) {
	t.Helper()
	ctx := context.Background()
	end = time.Now().Add(d)
	if err := admin.Do(ctx, "CLIENT", "PAUSE", d.Milliseconds(), "ALL").Err(); err != nil {
		t.Fatalf("CLIENT PAUSE: %v", err)
	}
	t.Cleanup(func() { WaitPauseEnd(t, admin, end) })
	return end
}

// WaitPauseEnd ждёт конец паузы и убеждается, что сервер отвечает.
func WaitPauseEnd(t *testing.T, admin *redis.Client, end time.Time) {
	t.Helper()
	time.Sleep(time.Until(end))
	deadline := time.Now().Add(adminReadTimeout)
	for {
		err := admin.Ping(context.Background()).Err()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("Redis не ответил после паузы: %v", err)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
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
