package app

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/db"
	"github.com/AndreyQuantum/golang-study-ms/ledger/migrations"
)

// MigrateFromEnv применяет встроенные миграции к базе из окружения (DATABASE_URL или DB_*, как у New).
func MigrateFromEnv(ctx context.Context) error {
	return Migrate(ctx, db.DSNFromEnv())
}

// Migrate применяет встроенные миграции goose (migrations.FS) к базе dsn: диалект postgres, стандартная таблица
// версий goose_db_version (та же, что у goose CLI), поэтому вызов идемпотентен и на базе, мигрированной через `goose up`.
// Параллельные запуски (несколько экземпляров с миграциями при старте) сериализуются advisory-блокировкой PostgreSQL.
func Migrate(ctx context.Context, dsn string) (err error) {
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("migrate: connect to PostgreSQL: %w", err)
	}
	defer func() { err = errors.Join(err, pool.Close()) }()

	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("migrate: session locker: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, pool, migrations.FS,
		goose.WithSessionLocker(locker),
		goose.WithDisableGlobalRegistry(true), // только SQL из migrations.FS, без Go-миграций из глобального реестра
	)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("migrate %s: %w", db.Redact(dsn), err)
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("migrate: read version: %w", err)
	}
	if len(results) == 0 {
		log.Printf("migrations: database is up to date (version %d)", version)
		return nil
	}
	log.Printf("migrations: applied %d, version %d", len(results), version)
	return nil
}
