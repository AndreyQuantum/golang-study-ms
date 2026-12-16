// Package app собирает сервис из конкретных реализаций: читает окружение, подключает PostgreSQL и Redis.
// Это единственное место, где знают и про БД, и про кеш.
package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/cache"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/db"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/metrics"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/pg"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
)

// App - собранный сервис ledger: сам сервис, обработчик метрик и закрытие ресурсов.
type App struct {
	Service service.Service
	// MetricsHandler отдаёт метрики кеша в формате Prometheus (GET /metrics). Его поднимает вызывающий код.
	MetricsHandler http.Handler
	// Close закрывает соединения; повторный вызов безопасен.
	Close func() error
}

// New подключается к PostgreSQL и Redis, как Open, но возвращает только сервис и функцию закрытия.
func New(ctx context.Context) (service.Service, func() error, error) {
	a, err := Open(ctx)
	if err != nil {
		return nil, nil, err
	}
	return a.Service, a.Close, nil
}

// Open подключается к PostgreSQL и Redis (настройки из окружения), проверяет соединение с PostgreSQL через ctx
// и возвращает сервис с кешем на ревизиях пользователя и метриками. Недоступный Redis не ошибка: предупреждение в лог
// и работа без кеша. Миграции не запускаются: схема должна быть применена (goose up).
// При ошибке возвращает nil, err и закрывает всё, что успело открыться.
func Open(ctx context.Context) (*App, error) {
	dsn := db.DSNFromEnv()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	log.Printf("connected to PostgreSQL (%s)", db.Redact(dsn))

	cfg, err := cache.ConfigFromEnv()
	if err != nil {
		_ = pool.Close()
		return nil, fmt.Errorf("cache config: %w", err)
	}
	// Redis - только кеш: без него сервис работает с базой, а клиент сам подключится, когда Redis появится.
	c := cache.New(cfg)
	if err := c.Ping(ctx); err != nil {
		log.Printf("WARNING: Redis unavailable at startup, running without cache until it is back: %v", err)
	} else {
		log.Printf("connected to Redis (%s, db %d)", cfg.Addr, cfg.DB)
	}

	st := pg.New(pool)
	repos := st.Repos()
	m := metrics.New()
	if cfg.BudgetsCache {
		log.Printf("budgets list cache: on (LEDGER_CACHE_BUDGETS)")
	} else {
		log.Printf("budgets list cache: off (default, set LEDGER_CACHE_BUDGETS=on to enable)")
	}
	svc := service.NewCached(service.New(repos, st), c, repos.Revisions,
		service.WithMetrics(m), service.WithBudgetsCache(cfg.BudgetsCache))

	var once sync.Once
	closeFn := func() error {
		var err error
		once.Do(func() {
			err = errors.Join(c.Close(), pool.Close())
		})
		return err
	}
	return &App{Service: svc, MetricsHandler: m.Handler(), Close: closeFn}, nil
}
