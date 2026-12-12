// Package ledger - публичный контракт учёта расходов и бюджетов: интерфейс Service, доменные типы, ошибки и константы.
//
// Весь код лежит в ledger/internal (domain, service, repository, app), а другие модули (gateway) не могут
// импортировать internal-пакеты. Поэтому этот пакет только выводит наружу нужные типы алиасами.
// Алиасы дают те же самые типы, так что errors.Is и errors.As работают у вызывающего кода.
// Пакет не тянет ни БД, ни Redis: фабрики New, Migrate и NewInMemory лежат в пакете ledger/ledgerapp.
//
// Service кроме записи, списков и отчёта умеет CSV: ExportTransactionsCSV отдаёт все транзакции
// (id,date,category,amount,description), ImportTransactionsCSV импортирует файл пулом воркеров. Ошибки файла
// (пустой, нет колонки date/category/amount, больше MaxImportItems строк) - *ValidationError с Field "file",
// ошибки строк - в ImportSummary.Errors, где ImportError.Index - номер строки файла (заголовок - строка 1).
package ledger

import (
	"context"
	"fmt"
	"io"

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

func CheckValid(v Validatable) error {
	return domain.CheckValid(v)
}

// LoadBudgets читает из r JSON-массив бюджетов ([{"category": "food", "limit": 5000}, ...]) и сохраняет каждый
// для пользователя userID через svc.SetBudget. Ридер читают потоком (для файла его оборачивают в bufio.Reader). Если JSON не разбирается
// или бюджет невалиден, ничего не сохраняется. Ошибка SetBudget прерывает загрузку: уже сохранённые бюджеты остаются.
func LoadBudgets(ctx context.Context, svc Service, userID int64, r io.Reader) error {
	budgets, err := domain.ParseBudgets(r)
	if err != nil {
		return fmt.Errorf("load budgets: %w", err)
	}
	for _, b := range budgets {
		if err := svc.SetBudget(ctx, userID, b); err != nil {
			return fmt.Errorf("load budgets: set budget %q: %w", b.Category, err)
		}
	}
	return nil
}
