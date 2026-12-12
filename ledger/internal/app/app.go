// Package app собирает сервис из конкретных реализаций: читает окружение, подключает PostgreSQL и Redis.
// Это единственное место, где знают и про БД, и про кеш.
package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/cache"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/db"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/pg"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
)

// New подключается к PostgreSQL и Redis (настройки из окружения), проверяет соединение с PostgreSQL через ctx
// и возвращает сервис и функцию закрытия ресурсов. Недоступный Redis не ошибка: предупреждение в лог и работа без кеша. Миграции не запускаются: схема должна быть применена (goose up).
// При ошибке возвращает nil, nil, err и закрывает всё, что успело открыться.
func New(ctx context.Context) (service.Service, func() error, error) {
	dsn := db.DSNFromEnv()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	log.Printf("connected to PostgreSQL (%s)", db.Redact(dsn))

	cfg, err := cache.ConfigFromEnv()
	if err != nil {
		_ = pool.Close()
		return nil, nil, fmt.Errorf("redis config: %w", err)
	}
	// Redis - только кеш: без него сервис работает с базой, а клиент сам подключится, когда Redis появится.
	c := cache.New(cfg)
	if err := c.Ping(ctx); err != nil {
		log.Printf("WARNING: Redis unavailable at startup, running without cache until it is back: %v", err)
	} else {
		log.Printf("connected to Redis (%s, db %d)", cfg.Addr, cfg.DB)
	}

	st := pg.New(pool)
	svc := service.NewCached(service.New(st.Repos(), st), c)

	var once sync.Once
	closeFn := func() error {
		var err error
		once.Do(func() {
			err = errors.Join(c.Close(), pool.Close())
		})
		return err
	}
	return svc, closeFn, nil
}
