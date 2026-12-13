// Package app собирает сервис Auth из конкретных реализаций: читает окружение, подключает PostgreSQL,
// применяет миграции, создаёт gRPC-сервер. Это единственное место, где знают и про БД, и про gRPC-обвязку.
package app

import (
	"context"
	"database/sql"
	"fmt"
	"log"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/db"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/repository/pg"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/service"
	"github.com/AndreyQuantum/golang-study-ms/auth/migrations"
	"github.com/AndreyQuantum/golang-study-ms/auth/token"
)

const (
	// MigrationsTable - таблица версий goose у auth. У ledger стандартная goose_db_version,
	// поэтому оба набора миграций живут в одной базе и не мешают друг другу.
	MigrationsTable = "auth_goose_db_version"
	// migrationsLockID - ключ advisory-блокировки goose: два экземпляра auth с -migrate не применяют миграции одновременно.
	migrationsLockID = 0x617574686d6967 // "authmig"
)

// OpenDB открывает пул к PostgreSQL и проверяет соединение (Ping через ctx).
func OpenDB(ctx context.Context, dsn string) (*sql.DB, error) {
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	log.Printf("connected to PostgreSQL (%s)", db.Redact(dsn))
	return pool, nil
}

// Migrate применяет встроенные миграции (migrations.FS) до последней версии. Повторный вызов ничего не делает.
func Migrate(ctx context.Context, pool *sql.DB) error {
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(migrationsLockID))
	if err != nil {
		return fmt.Errorf("migrations locker: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, pool, migrations.FS,
		goose.WithTableName(MigrationsTable),
		goose.WithSessionLocker(locker),
		goose.WithDisableGlobalRegistry(true),
	)
	if err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	for _, r := range results {
		log.Printf("migration applied: %s (%s)", r.Source.Path, r.Duration)
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("migrations version: %w", err)
	}
	log.Printf("migrations: database is at version %d", version)
	return nil
}

// NewService собирает сервис на PostgreSQL: репозиторий users и выпуск JWT по настройкам cfg.
func NewService(pool *sql.DB, cfg Config, opts ...service.Option) (service.Service, error) {
	issuer, err := token.NewIssuer(cfg.JWTSecret, cfg.JWTTTL)
	if err != nil {
		return nil, err
	}
	return service.New(pg.New(pool), issuer, opts...), nil
}
