package cache

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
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
	assert.Error(t, c.DeleteByPrefix(context.Background(), "p:"))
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

func TestDelete(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	require.NoError(t, c.SetJSON(ctx, "a", 1, time.Minute))
	require.NoError(t, c.SetJSON(ctx, "b", 2, time.Minute))
	require.NoError(t, c.Delete(ctx, "a", "b"))
	require.NoError(t, c.Delete(ctx))
	var n int
	ok, err := c.GetJSON(ctx, "a", &n)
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
	assert.Error(t, c.Delete(ctx, "k"))
}

// cmdRecorder - хук go-redis, запоминающий имена отправленных команд.
type cmdRecorder struct {
	mu   sync.Mutex
	cmds []string
}

func (r *cmdRecorder) DialHook(next redis.DialHook) redis.DialHook { return next }

func (r *cmdRecorder) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		r.mu.Lock()
		r.cmds = append(r.cmds, cmd.Name())
		r.mu.Unlock()
		return next(ctx, cmd)
	}
}

func (r *cmdRecorder) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		r.mu.Lock()
		for _, c := range cmds {
			r.cmds = append(r.cmds, c.Name())
		}
		r.mu.Unlock()
		return next(ctx, cmds)
	}
}

func (r *cmdRecorder) count(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.cmds {
		if c == name {
			n++
		}
	}
	return n
}

func TestDeleteByPrefix(t *testing.T) {
	tests := []struct {
		name     string
		keys     []string
		prefix   string
		wantLeft []string
	}{
		{"no keys", nil, "report:summary:", []string{}},
		{"only matching keys go",
			[]string{"report:summary:2025-09-01:2025-09-30", "report:summary:2025-10-01:2025-10-31", "budgets:all", "report:other"},
			"report:summary:", []string{"budgets:all", "report:other"}},
		{"nothing matches", []string{"budgets:all", "a"}, "report:summary:", []string{"a", "budgets:all"}},
		{"glob characters in prefix are literal",
			[]string{"a*b:1", "a*b:2", "axb:1", "a?c", "abc", "[x]1", "x1"},
			"a*b:", []string{"[x]1", "a?c", "abc", "axb:1", "x1"}},
		{"question mark and brackets are literal",
			[]string{"[x]1", "x1", "a?c", "abc"},
			"[x]", []string{"a?c", "abc", "x1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, mr := newTestCache(t)
			ctx := context.Background()
			for _, k := range tt.keys {
				require.NoError(t, mr.Set(k, "1"))
			}
			require.NoError(t, c.DeleteByPrefix(ctx, tt.prefix))
			left := mr.Keys()
			if left == nil {
				left = []string{}
			}
			assert.Equal(t, tt.wantLeft, left)
		})
	}
}

func TestDeleteByPrefixScansInBatches(t *testing.T) {
	c, mr := newTestCache(t)
	rec := &cmdRecorder{}
	c.client.AddHook(rec)
	ctx := context.Background()

	const n = 3*scanBatch + 7
	for i := range n {
		require.NoError(t, mr.Set(fmt.Sprintf("report:summary:%04d", i), "1"))
	}
	require.NoError(t, mr.Set("budgets:all", "1"))

	require.NoError(t, c.DeleteByPrefix(ctx, "report:summary:"))
	assert.Equal(t, []string{"budgets:all"}, mr.Keys())
	assert.Zero(t, rec.count("keys"), "KEYS блокирует Redis, нужен SCAN")
	assert.GreaterOrEqual(t, rec.count("scan"), 1)
	assert.GreaterOrEqual(t, rec.count("del"), 1)
}

func TestDeleteByPrefixRejectsEmptyPrefix(t *testing.T) {
	c, mr := newTestCache(t)
	require.NoError(t, mr.Set("a", "1"))
	assert.Error(t, c.DeleteByPrefix(context.Background(), ""))
	assert.Equal(t, []string{"a"}, mr.Keys(), "пустой префикс не удаляет всю базу")
}

func TestDeleteByPrefixServerDown(t *testing.T) {
	c, mr := newTestCache(t)
	mr.Close()
	assert.Error(t, c.DeleteByPrefix(context.Background(), "report:summary:"))
}

func TestDeleteByPrefixCanceledContext(t *testing.T) {
	c, mr := newTestCache(t)
	require.NoError(t, mr.Set("report:summary:x", "1"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, c.DeleteByPrefix(ctx, "report:summary:"), context.Canceled)
}
