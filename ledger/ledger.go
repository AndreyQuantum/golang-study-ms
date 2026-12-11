// Package ledger - публичная точка входа в учёт расходов и бюджетов.
//
// Весь код лежит в ledger/internal (domain, service, repository, app), а другие модули (gateway) не могут
// импортировать internal-пакеты. Поэтому этот пакет только выводит наружу нужные типы алиасами и фабрику.
// Алиасы дают те же самые типы, так что errors.Is и errors.As работают у вызывающего кода.
//
// Service кроме записи, списков и отчёта умеет CSV: ExportTransactionsCSV отдаёт все транзакции
// (id,date,category,amount,description), ImportTransactionsCSV импортирует файл пулом воркеров. Ошибки файла
// (пустой, нет колонки date/category/amount, больше MaxImportItems строк) - *ValidationError с Field "file",
// ошибки строк - в ImportSummary.Errors, где ImportError.Index - номер строки файла (заголовок - строка 1).
package ledger

import (
	"context"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/app"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
)

type (
	Service         = service.Service
	Transaction     = domain.Transaction
	Budget          = domain.Budget
	Validatable     = domain.Validatable
	ValidationError = domain.ValidationError
	ReportSummary   = domain.ReportSummary
	CategoryTotal   = domain.CategoryTotal
	ImportSummary   = domain.ImportSummary
	ImportError     = domain.ImportError
)

const (
	DefaultImportWorkers = domain.DefaultImportWorkers
	MaxImportWorkers     = domain.MaxImportWorkers
	MaxImportItems       = domain.MaxImportItems
)

var ErrBudgetExceeded = domain.ErrBudgetExceeded

// New подключается к PostgreSQL и Redis (настройки из окружения) и возвращает сервис
// и функцию закрытия соединений. Миграции не запускаются.
func New(ctx context.Context) (Service, func() error, error) {
	return app.New(ctx)
}

// Migrate применяет встроенные в бинарь миграции (каталог migrations, goose, таблица goose_db_version) к базе
// из того же окружения, что и New (DATABASE_URL или DB_*). Повторный вызов на мигрированной базе ничего не меняет.
// New миграции не запускает: Migrate вызывают явно, например по флагу при старте.
func Migrate(ctx context.Context) error {
	return app.MigrateFromEnv(ctx)
}

// NewInMemory возвращает сервис на репозиториях в памяти: для тестов и демо без БД.
func NewInMemory() Service {
	return app.NewInMemory()
}

func CheckValid(v Validatable) error {
	return domain.CheckValid(v)
}
