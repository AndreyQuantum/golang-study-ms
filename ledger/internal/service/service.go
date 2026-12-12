// Package service - бизнес-логика ledger: валидация, правило бюджета, отчёт.
// Знает только интерфейсы domain, о способе хранения ничего не знает.
package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

const dateLayout = domain.DateLayout

// Service - то, что видят gateway и демо. Первым параметром всегда идёт ctx, вторым - userID: данные разных
// пользователей изолированы, userID <= 0 - *domain.ValidationError с Field "user_id".
type Service interface {
	SetBudget(ctx context.Context, userID int64, b domain.Budget) error
	ListBudgets(ctx context.Context, userID int64) ([]domain.Budget, error)
	AddTransaction(ctx context.Context, userID int64, tx domain.Transaction) (domain.Transaction, error)
	ListTransactions(ctx context.Context, userID int64) ([]domain.Transaction, error)
	GetReportSummary(ctx context.Context, userID int64, from, to time.Time) (domain.ReportSummary, error)
	// ImportTransactions добавляет пакет транзакций пулом из workers горутин; см. import.go.
	ImportTransactions(ctx context.Context, userID int64, txs []domain.Transaction, workers int) (domain.ImportSummary, error)
	// ExportTransactionsCSV отдаёт все транзакции в CSV в порядке ListTransactions; см. csv.go.
	ExportTransactionsCSV(ctx context.Context, userID int64) ([]byte, error)
	// ImportTransactionsCSV импортирует транзакции из CSV пулом ImportTransactions. Ошибки файла - *domain.ValidationError
	// с Field "file"; ошибки строк - в сводке, ImportError.Index = номер строки файла; см. csv.go.
	ImportTransactionsCSV(ctx context.Context, userID int64, data []byte, workers int) (domain.ImportSummary, error)
}

type service struct {
	repos domain.Repos
	tx    domain.TxManager

	heartbeat  time.Duration                    // период строк heartbeat при расчёте отчёта
	logf       func(format string, args ...any) // куда писать heartbeat и сообщения об отмене
	maxWorkers int                              // сколько категорий отчёта считается одновременно
}

// New создаёт сервис. Опции нужны тестам (интервал heartbeat, лог, число воркеров); без них берутся значения по умолчанию.
func New(repos domain.Repos, tx domain.TxManager, opts ...Option) Service {
	s := &service{
		repos:      repos,
		tx:         tx,
		heartbeat:  defaultHeartbeat,
		logf:       log.Printf,
		maxWorkers: defaultMaxWorkers,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *service) SetBudget(ctx context.Context, userID int64, b domain.Budget) error {
	if err := domain.ValidateUserID(userID); err != nil {
		return err
	}
	if err := b.Validate(); err != nil {
		return err
	}
	return s.repos.Budgets.Upsert(ctx, userID, b)
}

func (s *service) ListBudgets(ctx context.Context, userID int64) ([]domain.Budget, error) {
	if err := domain.ValidateUserID(userID); err != nil {
		return nil, err
	}
	return s.repos.Budgets.List(ctx, userID)
}

// AddTransaction проверяет правило "сумма по категории за календарный месяц (UTC) даты транзакции + новая сумма
// <= лимит" и сохраняет расход.
// Проверка и вставка идут в одной транзакции под блокировкой бюджета категории, поэтому параллельные
// запросы не могут вместе превысить лимит. Запись расхода - последняя операция внутри транзакции.
func (s *service) AddTransaction(ctx context.Context, userID int64, t domain.Transaction) (domain.Transaction, error) {
	if err := domain.ValidateUserID(userID); err != nil {
		return domain.Transaction{}, err
	}
	if err := t.Validate(); err != nil {
		return domain.Transaction{}, err
	}
	t.Amount = round2(t.Amount)
	t.Date = dayUTC(t.Date)
	t.UserID = userID

	var saved domain.Transaction
	err := s.tx.WithinTx(ctx, func(ctx context.Context, r domain.Repos) error {
		b, err := r.Budgets.GetByCategoryForUpdate(ctx, userID, t.Category)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			// у категории нет лимита
		case err != nil:
			return fmt.Errorf("lock budget: %w", err)
		default:
			monthStart, monthEnd := monthBounds(t.Date)
			spent, err := r.Expenses.SumByCategoryBetween(ctx, userID, t.Category, monthStart, monthEnd)
			if err != nil {
				return fmt.Errorf("check budget: %w", err)
			}
			limit, amount := domain.MoneyFromFloat(b.Limit), domain.MoneyFromFloat(t.Amount)
			if spent+amount > limit {
				return fmt.Errorf("%w: category %q, limit %s, spent %s, new %s",
					domain.ErrBudgetExceeded, t.Category, limit, spent, amount)
			}
		}
		saved, err = r.Expenses.Add(ctx, userID, t)
		return err
	})
	if err != nil {
		return domain.Transaction{}, err
	}
	return saved, nil
}

func (s *service) ListTransactions(ctx context.Context, userID int64) ([]domain.Transaction, error) {
	if err := domain.ValidateUserID(userID); err != nil {
		return nil, err
	}
	return s.repos.Expenses.List(ctx, userID)
}

// monthBounds возвращает первый и последний день календарного месяца (UTC), в который попадает d.
func monthBounds(d time.Time) (first, last time.Time) {
	d = d.UTC()
	first = time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC)
	last = first.AddDate(0, 1, -1)
	return first, last
}

// monthsInInterval возвращает число календарных месяцев (UTC), которые задевает интервал [from, to] (включительно).
// Отчёт за один месяц - 1, за квартал - 3, за 31.10..01.11 - 2.
func monthsInInterval(from, to time.Time) int {
	from, to = from.UTC(), to.UTC()
	return (to.Year()-from.Year())*12 + int(to.Month()) - int(from.Month()) + 1
}

// validateInterval проверяет границы отчёта; её вызывают и сервис, и кеш-декоратор до обращения к Redis.
func validateInterval(from, to time.Time) error {
	if from.IsZero() {
		return &domain.ValidationError{Field: "from", Message: "from must be set"}
	}
	if to.IsZero() {
		return &domain.ValidationError{Field: "to", Message: "to must be set"}
	}
	if dayUTC(from).After(dayUTC(to)) {
		return &domain.ValidationError{Field: "from", Message: "from must not be after to"}
	}
	return nil
}
