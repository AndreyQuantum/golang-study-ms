package cache

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/redistest"
)

// Тесты на настоящем Redis (LEDGER_TEST_REDIS_ADDR, например 127.0.0.1:26379). Без переменной пропускаются: фейк
// (miniredis) не умеет CLIENT PAUSE и не воспроизводит поведение таймаутов клиента на зависшем сервере.
// Тесты используют отдельную базу redisTestDB и чистят только её.
const redisTestDB = redistest.DB

func realRedis(t *testing.T) (*Cache, *redis.Client) {
	t.Helper()
	addr := redistest.Addr(t) // пропуск без переменной; замок: CLIENT PAUSE замораживает весь сервер
	c := New(Config{Addr: addr, DB: redisTestDB})
	require.NoError(t, c.Ping(context.Background()), "Redis по LEDGER_TEST_REDIS_ADDR недоступен")
	// второй клиент для управления сервером: таймаут чтения у него длиннее любой паузы теста
	admin := redistest.Admin(t, addr)
	require.NoError(t, admin.FlushDB(context.Background()).Err())
	t.Cleanup(func() {
		// паузы тестов уже дождались (redistest.Pause), поэтому FLUSHDB не упрётся в замороженный сервер
		_ = admin.FlushDB(context.Background()).Err()
		_ = c.Close()
	})
	return c, admin
}

func TestRealRedisSetGetTTL(t *testing.T) {
	c, admin := realRedis(t)
	ctx := context.Background()

	require.NoError(t, c.SetJSON(ctx, "report:summary:1:r1:a", payload{Name: "a", Value: 1.5}, 30*time.Second))

	var got payload
	ok, err := c.GetJSON(ctx, "report:summary:1:r1:a", &got)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, payload{Name: "a", Value: 1.5}, got)

	ttl, err := admin.TTL(ctx, "report:summary:1:r1:a").Result()
	require.NoError(t, err)
	assert.Greater(t, ttl, 25*time.Second)
	assert.LessOrEqual(t, ttl, 30*time.Second)

	ok, err = c.GetJSON(ctx, "missing", &got)
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestRealRedisExpiry(t *testing.T) {
	c, _ := realRedis(t)
	ctx := context.Background()
	require.NoError(t, c.SetJSON(ctx, "short", payload{Name: "x"}, 100*time.Millisecond))
	time.Sleep(250 * time.Millisecond)
	var got payload
	ok, err := c.GetJSON(ctx, "short", &got)
	require.NoError(t, err)
	assert.False(t, ok, "ключ истёк по TTL")
}

func TestRealRedisCorruptedValue(t *testing.T) {
	c, admin := realRedis(t)
	ctx := context.Background()
	require.NoError(t, admin.Set(ctx, "k", "{not json", 0).Err())
	var got payload
	ok, err := c.GetJSON(ctx, "k", &got)
	assert.Error(t, err)
	assert.False(t, ok)
}

// TestRealRedisPausedServerFailsFast: CLIENT PAUSE замораживает ответы сервера. Клиент кеша не должен ждать дольше своих
// коротких таймаутов (readTimeout/writeTimeout 250 мс) и не повторяет команду.
func TestRealRedisPausedServerFailsFast(t *testing.T) {
	c, admin := realRedis(t)
	ctx := context.Background()
	require.NoError(t, c.SetJSON(ctx, "k", payload{Name: "a"}, time.Minute))

	pauseEnd := redistest.Pause(t, admin, 1500*time.Millisecond)

	start := time.Now()
	var got payload
	_, err := c.GetJSON(ctx, "k", &got)
	assert.Error(t, err, "чтение при паузе Redis - ошибка по таймауту")
	// один таймаут чтения (250 мс); с одним повтором вышло бы около 510 мс
	assert.Less(t, time.Since(start), 450*time.Millisecond, "без повторов: один таймаут, а не несколько")

	start = time.Now()
	err = c.SetJSON(ctx, "k2", payload{Name: "b"}, time.Minute)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 450*time.Millisecond, "запись тоже без повторов")

	// таймаут из контекста вызова тоже соблюдается (так ограничивает декоратор: cacheOpTimeout 300 мс)
	cctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	start = time.Now()
	_, err = c.GetJSON(cctx, "k", &got)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 400*time.Millisecond)

	// CLIENT UNPAUSE на Redis 7.4 сам ждёт конец паузы, поэтому ждём её истечения
	redistest.WaitPauseEnd(t, admin, pauseEnd)
	ok, err := c.GetJSON(ctx, "k", &got)
	require.NoError(t, err, "после истечения паузы клиент работает")
	assert.True(t, ok)
}

// TestRealRedisKeysAreIndependent: ключи разных ревизий живут рядом и не мешают друг другу (схема без SCAN и DEL).
func TestRealRedisKeysAreIndependent(t *testing.T) {
	c, _ := realRedis(t)
	ctx := context.Background()
	for rev := 1; rev <= 3; rev++ {
		require.NoError(t, c.SetJSON(ctx, fmt.Sprintf("report:summary:1:r%d", rev), payload{Value: float64(rev)}, time.Minute))
	}
	for rev := 1; rev <= 3; rev++ {
		var got payload
		ok, err := c.GetJSON(ctx, fmt.Sprintf("report:summary:1:r%d", rev), &got)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.EqualValues(t, rev, got.Value)
	}
}
