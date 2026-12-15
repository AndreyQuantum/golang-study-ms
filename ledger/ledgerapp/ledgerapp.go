// Package ledgerapp собирает сервис ledger из конкретных реализаций: PostgreSQL, Redis или память.
//
// Корневой пакет ledger - только контракт (интерфейс Service, типы, ошибки), поэтому gateway, который его
// импортирует, не получает транзитивно ни database/sql, ни pgx, ни go-redis, ни goose. Фабрики лежат здесь:
// их импортируют только исполняемые команды ledger (cmd/ledger, cmd/demo) и тесты.
package ledgerapp

import (
	"context"
	"net/http"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/app"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgertest"
)

// New подключается к PostgreSQL и Redis (настройки из окружения) и возвращает сервис
// и функцию закрытия соединений. Миграции не запускаются.
func New(ctx context.Context) (ledger.Service, func() error, error) {
	return app.New(ctx)
}

// App - собранный сервис с обработчиком метрик кеша. MetricsHandler отдаёт формат Prometheus (GET /metrics),
// HTTP-сервер для него поднимает вызывающий код (cmd/ledger).
type App struct {
	Service        ledger.Service
	MetricsHandler http.Handler
	// Close закрывает соединения; повторный вызов безопасен.
	Close func() error
}

// Open делает то же, что New, и дополнительно отдаёт обработчик метрик.
func Open(ctx context.Context) (*App, error) {
	a, err := app.Open(ctx)
	if err != nil {
		return nil, err
	}
	return &App{Service: a.Service, MetricsHandler: a.MetricsHandler, Close: a.Close}, nil
}

// Migrate применяет встроенные в бинарь миграции (каталог migrations, goose, таблица goose_db_version) к базе
// из того же окружения, что и New (DATABASE_URL или DB_*). Повторный вызов на мигрированной базе ничего не меняет.
// New миграции не запускает: Migrate вызывают явно, например по флагу при старте.
func Migrate(ctx context.Context) error {
	return app.MigrateFromEnv(ctx)
}

// NewInMemory возвращает сервис на репозиториях в памяти: для тестов и демо без БД.
func NewInMemory() ledger.Service {
	return ledgertest.NewInMemory()
}
