package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

type Config struct {
	Addr     string
	Password string
	DB       int
}

func ConfigFromEnv() (Config, error) {
	cfg := Config{Addr: "localhost:6379", Password: os.Getenv("REDIS_PASSWORD")}
	if v := os.Getenv("REDIS_ADDR"); v != "" {
		cfg.Addr = v
	}
	if v := os.Getenv("REDIS_DB"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("REDIS_DB must be a non-negative integer, got %q", v)
		}
		cfg.DB = n
	}
	return cfg, nil
}

type Cache struct {
	client *redis.Client
}

// Таймауты клиента Redis. Кеш - вспомогательный: недоступный Redis не должен заметно задерживать запрос, поэтому
// каждая операция (подключение, чтение, запись, ожидание соединения из пула) ограничена долями секунды.
const (
	dialTimeout  = 250 * time.Millisecond
	readTimeout  = 250 * time.Millisecond
	writeTimeout = 250 * time.Millisecond
	poolTimeout  = 250 * time.Millisecond
	// pingTimeout - предел проверки Redis при старте сервиса.
	pingTimeout = 2 * time.Second
)

// redisOptions - настройки клиента: короткие таймауты, без повторов (в go-redis MaxRetries -1 отключает их,
// а 0 означает значение по умолчанию - 3 повтора), таймаут из контекста вызова учитывается.
func redisOptions(cfg Config) *redis.Options {
	return &redis.Options{
		Addr:                  cfg.Addr,
		Password:              cfg.Password,
		DB:                    cfg.DB,
		DialTimeout:           dialTimeout,
		ReadTimeout:           readTimeout,
		WriteTimeout:          writeTimeout,
		PoolTimeout:           poolTimeout,
		MaxRetries:            -1,
		ContextTimeoutEnabled: true,
	}
}

// New создаёт клиент Redis. Соединение ленивое: недоступный Redis не мешает создать Cache, клиент подключится сам,
// когда сервер появится. Доступность при старте проверяет Ping.
func New(cfg Config) *Cache {
	return &Cache{client: redis.NewClient(redisOptions(cfg))}
}

// Ping проверяет соединение с Redis (не дольше pingTimeout).
func (c *Cache) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := c.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("ping redis %s: %w", c.client.Options().Addr, err)
	}
	return nil
}

func (c *Cache) GetJSON(ctx context.Context, key string, dst any) (bool, error) {
	data, err := c.client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("redis get %s: %w", key, err)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return false, fmt.Errorf("decode cached %s: %w", key, err)
	}
	return true, nil
}

func (c *Cache) SetJSON(ctx context.Context, key string, v any, ttl time.Duration) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode %s: %w", key, err)
	}
	if err := c.client.Set(ctx, key, data, ttl).Err(); err != nil {
		return fmt.Errorf("redis set %s: %w", key, err)
	}
	return nil
}

func (c *Cache) Delete(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	if err := c.client.Del(ctx, keys...).Err(); err != nil {
		return fmt.Errorf("redis del: %w", err)
	}
	return nil
}

// scanBatch - подсказка COUNT для SCAN: сколько ключей Redis просматривает за один шаг (и максимум, удаляемый одним DEL
// в обычном случае). Небольшие шаги не блокируют Redis надолго, в отличие от KEYS.
const scanBatch = 100

// DeleteByPrefix удаляет все ключи, начинающиеся с prefix: SCAN с MATCH prefix* по курсору и DEL найденных ключей
// после каждого шага. Спецсимволы glob в prefix (*, ?, [, ], \) экранируются и сравниваются буквально.
// Пустой prefix - ошибка, чтобы случайно не очистить всю базу. Ключи, созданные во время обхода, могут остаться.
func (c *Cache) DeleteByPrefix(ctx context.Context, prefix string) error {
	if prefix == "" {
		return errors.New("redis delete by prefix: empty prefix")
	}
	pattern := escapeGlob(prefix) + "*"
	var cursor uint64
	for {
		keys, next, err := c.client.Scan(ctx, cursor, pattern, scanBatch).Result()
		if err != nil {
			return fmt.Errorf("redis scan %s: %w", pattern, err)
		}
		if len(keys) > 0 {
			if err := c.client.Del(ctx, keys...).Err(); err != nil {
				return fmt.Errorf("redis del %s: %w", pattern, err)
			}
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
}

// escapeGlob экранирует символы шаблона Redis MATCH.
func escapeGlob(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '*', '?', '[', ']', '\\':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (c *Cache) Close() error {
	return c.client.Close()
}
