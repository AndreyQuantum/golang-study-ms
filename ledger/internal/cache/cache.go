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
	// BudgetsCache - кеш списка бюджетов включён (LEDGER_CACHE_BUDGETS). По умолчанию выключен.
	BudgetsCache bool
}

// ParseOnOff разбирает переключатель: on|off, true|false, 1|0 (регистр не важен). Пустая строка - def.
func ParseOnOff(v string, def bool) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return def, nil
	case "on", "true", "1":
		return true, nil
	case "off", "false", "0":
		return false, nil
	}
	return false, fmt.Errorf("must be on|off, true|false or 1|0, got %q", v)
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
	on, err := ParseOnOff(os.Getenv("LEDGER_CACHE_BUDGETS"), false)
	if err != nil {
		return Config{}, fmt.Errorf("LEDGER_CACHE_BUDGETS: %w", err)
	}
	cfg.BudgetsCache = on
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

func (c *Cache) Close() error {
	return c.client.Close()
}
