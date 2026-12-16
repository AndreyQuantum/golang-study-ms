package cache

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type payload struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

func newTestCache(t *testing.T) (*Cache, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	c := New(Config{Addr: mr.Addr()})
	require.NoError(t, c.Ping(context.Background()))
	t.Cleanup(func() { _ = c.Close() })
	return c, mr
}

func TestConfigFromEnv(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		t.Setenv("REDIS_ADDR", "")
		t.Setenv("REDIS_DB", "")
		t.Setenv("REDIS_PASSWORD", "")
		cfg, err := ConfigFromEnv()
		require.NoError(t, err)
		assert.Equal(t, Config{Addr: "localhost:6379"}, cfg)
	})
	t.Run("custom", func(t *testing.T) {
		t.Setenv("REDIS_ADDR", "redis:6380")
		t.Setenv("REDIS_DB", "3")
		t.Setenv("REDIS_PASSWORD", "pw")
		cfg, err := ConfigFromEnv()
		require.NoError(t, err)
		assert.Equal(t, Config{Addr: "redis:6380", Password: "pw", DB: 3}, cfg)
	})
	t.Run("bad db", func(t *testing.T) {
		t.Setenv("REDIS_DB", "abc")
		_, err := ConfigFromEnv()
		assert.Error(t, err)
	})
	t.Run("negative db", func(t *testing.T) {
		t.Setenv("REDIS_DB", "-1")
		_, err := ConfigFromEnv()
		assert.Error(t, err)
	})
}

func TestConfigFromEnvBudgetsCache(t *testing.T) {
	for v, want := range map[string]bool{
		"": false, "off": false, "OFF": false, "false": false, "0": false,
		"on": true, "ON": true, "true": true, "True": true, "1": true, " on ": true,
	} {
		t.Run("value "+v, func(t *testing.T) {
			t.Setenv("LEDGER_CACHE_BUDGETS", v)
			cfg, err := ConfigFromEnv()
			require.NoError(t, err)
			assert.Equal(t, want, cfg.BudgetsCache)
		})
	}
	for _, v := range []string{"yes", "2", "enabled", "onn"} {
		t.Run("bad "+v, func(t *testing.T) {
			t.Setenv("LEDGER_CACHE_BUDGETS", v)
			_, err := ConfigFromEnv()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "LEDGER_CACHE_BUDGETS")
		})
	}
}

func TestPingUnreachable(t *testing.T) {
	c := New(Config{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = c.Close() })
	assert.Error(t, c.Ping(context.Background()))
}

func TestRedisOptions(t *testing.T) {
	o := redisOptions(Config{Addr: "r:6379", Password: "pw", DB: 2})
	assert.Equal(t, "r:6379", o.Addr)
	assert.Equal(t, "pw", o.Password)
	assert.Equal(t, 2, o.DB)
	for name, d := range map[string]time.Duration{"dial": o.DialTimeout, "read": o.ReadTimeout, "write": o.WriteTimeout, "pool": o.PoolTimeout} {
		assert.Positive(t, d, name)
		assert.LessOrEqual(t, d, 300*time.Millisecond, name)
	}
	assert.Equal(t, -1, o.MaxRetries, "повторы отключены")
	assert.True(t, o.ContextTimeoutEnabled)
}

// TestUnreachableFailsFast: операции с недоступным Redis возвращают ошибку быстро, а не висят.
func TestUnreachableFailsFast(t *testing.T) {
	mr := miniredis.RunT(t)
	c := New(Config{Addr: mr.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.Ping(context.Background()))
	mr.Close()

	start := time.Now()
	var got payload
	_, err := c.GetJSON(context.Background(), "k", &got)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestSetGetJSON(t *testing.T) {
	c, mr := newTestCache(t)
	ctx := context.Background()

	require.NoError(t, c.SetJSON(ctx, "k", payload{Name: "a", Value: 1.5}, time.Minute))

	var got payload
	ok, err := c.GetJSON(ctx, "k", &got)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, payload{Name: "a", Value: 1.5}, got)
	assert.Equal(t, time.Minute, mr.TTL("k"))
}

func TestGetJSONMiss(t *testing.T) {
	c, _ := newTestCache(t)
	var got payload
	ok, err := c.GetJSON(context.Background(), "missing", &got)
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestGetJSONCorrupted(t *testing.T) {
	c, mr := newTestCache(t)
	require.NoError(t, mr.Set("k", "not json"))
	var got payload
	ok, err := c.GetJSON(context.Background(), "k", &got)
	assert.Error(t, err)
	assert.False(t, ok)
}

func TestExpiry(t *testing.T) {
	c, mr := newTestCache(t)
	ctx := context.Background()
	require.NoError(t, c.SetJSON(ctx, "k", payload{Name: "a"}, 30*time.Second))
	mr.FastForward(31 * time.Second)
	var got payload
	ok, err := c.GetJSON(ctx, "k", &got)
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestErrorsWhenServerDown(t *testing.T) {
	c, mr := newTestCache(t)
	mr.Close()
	ctx := context.Background()
	var n int
	_, err := c.GetJSON(ctx, "k", &n)
	assert.Error(t, err)
	assert.Error(t, c.SetJSON(ctx, "k", 1, time.Minute))
}
