package service

import (
	"context"
	"log"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

const (
	cacheTTL        = 30 * time.Second
	budgetsCacheKey = "budgets:all"
	// reportKeyPrefix - общий префикс ключей отчёта; по нему кеш отчётов сбрасывается после записей.
	reportKeyPrefix = "report:summary:"
	// invalidateTimeout ограничивает сброс кеша, который идёт и после отмены ctx запроса.
	invalidateTimeout = 2 * time.Second
)

// Cache - хранилище JSON с TTL (в проде Redis). Если оно недоступно, сервис работает без него.
type Cache interface {
	GetJSON(ctx context.Context, key string, dst any) (bool, error)
	SetJSON(ctx context.Context, key string, v any, ttl time.Duration) error
	Delete(ctx context.Context, keys ...string) error
	// DeleteByPrefix удаляет все ключи, начинающиеся с prefix (в Redis - SCAN MATCH prefix* и DEL, не KEYS).
	DeleteByPrefix(ctx context.Context, prefix string) error
}

type cached struct {
	Service
	cache Cache
	ttl   time.Duration
}

// NewCached кеширует отчёт (ключ на интервал) и список бюджетов на 30 секунд.
// Сброс: SetBudget удаляет список бюджетов; успешные AddTransaction и SetBudget, а также импорт (JSON и CSV), принявший
// хотя бы одну транзакцию, удаляют все отчёты (ключи report:summary:*). Остальные методы проксируются.
// Ошибки кеша только логируются, запрос берётся из inner.
func NewCached(inner Service, c Cache) Service {
	return &cached{Service: inner, cache: c, ttl: cacheTTL}
}

func reportKey(from, to time.Time) string {
	return reportKeyPrefix + from.UTC().Format(dateLayout) + ":" + to.UTC().Format(dateLayout)
}

func (s *cached) SetBudget(ctx context.Context, b domain.Budget) error {
	if err := s.Service.SetBudget(ctx, b); err != nil {
		return err
	}
	if err := s.cache.Delete(ctx, budgetsCacheKey); err != nil {
		log.Printf("cache invalidate %s: %v", budgetsCacheKey, err)
	}
	s.invalidateReports(ctx) // у отчёта меняются бюджет и процент
	return nil
}

func (s *cached) AddTransaction(ctx context.Context, tx domain.Transaction) (domain.Transaction, error) {
	saved, err := s.Service.AddTransaction(ctx, tx)
	if err != nil {
		return domain.Transaction{}, err
	}
	s.invalidateReports(ctx)
	return saved, nil
}

// ImportTransactions сбрасывает отчёты, если принята хотя бы одна транзакция, в том числе при частичной сводке
// с ошибкой ctx: принятые элементы уже в базе.
func (s *cached) ImportTransactions(ctx context.Context, txs []domain.Transaction, workers int) (domain.ImportSummary, error) {
	summary, err := s.Service.ImportTransactions(ctx, txs, workers)
	if summary.Accepted > 0 {
		s.invalidateReports(ctx)
	}
	return summary, err
}

// ImportTransactionsCSV сбрасывает отчёты так же, как ImportTransactions.
func (s *cached) ImportTransactionsCSV(ctx context.Context, data []byte, workers int) (domain.ImportSummary, error) {
	summary, err := s.Service.ImportTransactionsCSV(ctx, data, workers)
	if summary.Accepted > 0 {
		s.invalidateReports(ctx)
	}
	return summary, err
}

// ExportTransactionsCSV кеш не использует.
func (s *cached) ExportTransactionsCSV(ctx context.Context) ([]byte, error) {
	return s.Service.ExportTransactionsCSV(ctx)
}

// invalidateReports удаляет все кешированные отчёты. Данные уже записаны, поэтому сброс идёт и после отмены ctx
// запроса: контекст без отмены (значения сохраняются) с собственным таймаутом. Ошибка только логируется:
// в худшем случае отчёт отстаёт до истечения TTL.
func (s *cached) invalidateReports(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), invalidateTimeout)
	defer cancel()
	if err := s.cache.DeleteByPrefix(ctx, reportKeyPrefix); err != nil {
		log.Printf("cache invalidate %s*: %v", reportKeyPrefix, err)
	}
}

func (s *cached) ListBudgets(ctx context.Context) ([]domain.Budget, error) {
	var hit []domain.Budget
	if s.lookup(ctx, budgetsCacheKey, &hit) {
		return hit, nil
	}
	budgets, err := s.Service.ListBudgets(ctx)
	if err != nil {
		return nil, err
	}
	s.store(ctx, budgetsCacheKey, budgets)
	return budgets, nil
}

func (s *cached) GetReportSummary(ctx context.Context, from, to time.Time) (domain.ReportSummary, error) {
	if err := validateInterval(from, to); err != nil {
		return domain.ReportSummary{}, err
	}
	key := reportKey(from, to)
	var hit domain.ReportSummary
	if s.lookup(ctx, key, &hit) {
		return hit, nil
	}
	report, err := s.Service.GetReportSummary(ctx, from, to)
	if err != nil {
		return domain.ReportSummary{}, err
	}
	s.store(ctx, key, report)
	return report, nil
}

func (s *cached) lookup(ctx context.Context, key string, dst any) bool {
	ok, err := s.cache.GetJSON(ctx, key, dst)
	switch {
	case err != nil:
		log.Printf("cache error for %s, falling back to database: %v", key, err)
		return false
	case ok:
		log.Printf("cache hit %s", key)
		return true
	default:
		log.Printf("cache miss %s", key)
		return false
	}
}

func (s *cached) store(ctx context.Context, key string, v any) {
	if err := s.cache.SetJSON(ctx, key, v, s.ttl); err != nil {
		log.Printf("cache set %s: %v", key, err)
	}
}
