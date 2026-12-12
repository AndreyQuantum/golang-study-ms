package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"strconv"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

const (
	cacheTTL           = 30 * time.Second
	budgetsCachePrefix = "budgets:"
	// reportKeyPrefix - общий префикс ключей отчёта; по нему кеш отчётов сбрасывается после записей.
	reportKeyPrefix = "report:summary:"
	// invalidateTimeout ограничивает сброс кеша, который идёт и после отмены ctx запроса. Запись уже в базе, поэтому
	// зависший Redis не должен задерживать ответ дольше этого времени.
	invalidateTimeout = 500 * time.Millisecond
	// cacheOpTimeout ограничивает чтение и запись кеша в запросе: недоступный Redis не должен съедать таймаут запроса.
	cacheOpTimeout = 300 * time.Millisecond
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

// NewCached кеширует отчёт (ключ report:summary:<user>:<from>:<to>) и список бюджетов (ключ budgets:<user>) на 30 секунд.
// Сброс: SetBudget удаляет список бюджетов пользователя; успешные AddTransaction и SetBudget, а также импорт (JSON и CSV),
// принявший хотя бы одну транзакцию, удаляют все отчёты этого же пользователя (ключи report:summary:<user>:*), чужие ключи
// не затрагиваются. Остальные методы проксируются.
// Ошибки кеша только логируются, запрос берётся из inner.
func NewCached(inner Service, c Cache) Service {
	return &cached{Service: inner, cache: c, ttl: cacheTTL}
}

// userReportPrefix - префикс ключей отчётов одного пользователя: report:summary:<user>:. Сброс по нему не задевает
// чужие ключи (в том числе у user 1 и 12: двоеточие после номера отделяет префиксы).
func userReportPrefix(userID int64) string {
	return reportKeyPrefix + strconv.FormatInt(userID, 10) + ":"
}

func reportKey(userID int64, from, to time.Time) string {
	return userReportPrefix(userID) + from.UTC().Format(dateLayout) + ":" + to.UTC().Format(dateLayout)
}

func budgetsKey(userID int64) string {
	return budgetsCachePrefix + strconv.FormatInt(userID, 10)
}

func (s *cached) SetBudget(ctx context.Context, userID int64, b domain.Budget) error {
	if err := s.Service.SetBudget(ctx, userID, b); err != nil {
		return err
	}
	// один общий срок на оба сброса: зависший Redis задерживает ответ не дольше invalidateTimeout
	ictx, cancel := invalidateContext(ctx)
	defer cancel()
	s.invalidateBudgets(ictx, userID)
	s.invalidateReports(ictx, userID) // у отчёта меняются бюджет и процент
	return nil
}

func (s *cached) AddTransaction(ctx context.Context, userID int64, tx domain.Transaction) (domain.Transaction, error) {
	saved, err := s.Service.AddTransaction(ctx, userID, tx)
	if err != nil {
		return domain.Transaction{}, err
	}
	s.invalidateReportsBounded(ctx, userID)
	return saved, nil
}

// ImportTransactions сбрасывает отчёты, если принята хотя бы одна транзакция, в том числе при частичной сводке
// с ошибкой ctx: принятые элементы уже в базе.
func (s *cached) ImportTransactions(ctx context.Context, userID int64, txs []domain.Transaction, workers int) (domain.ImportSummary, error) {
	summary, err := s.Service.ImportTransactions(ctx, userID, txs, workers)
	if summary.Accepted > 0 {
		s.invalidateReportsBounded(ctx, userID)
	}
	return summary, err
}

// ImportTransactionsCSV сбрасывает отчёты так же, как ImportTransactions.
func (s *cached) ImportTransactionsCSV(ctx context.Context, userID int64, data []byte, workers int) (domain.ImportSummary, error) {
	summary, err := s.Service.ImportTransactionsCSV(ctx, userID, data, workers)
	if summary.Accepted > 0 {
		s.invalidateReportsBounded(ctx, userID)
	}
	return summary, err
}

// ExportTransactionsCSV кеш не использует.
func (s *cached) ExportTransactionsCSV(ctx context.Context, userID int64) ([]byte, error) {
	return s.Service.ExportTransactionsCSV(ctx, userID)
}

// invalidateContext - контекст сброса кеша: значения ctx сохраняются, отмена запроса не действует, срок invalidateTimeout.
func invalidateContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), invalidateTimeout)
}

// invalidateBudgets удаляет кешированный список бюджетов; ctx получен из invalidateContext, ошибка только логируется.
func (s *cached) invalidateBudgets(ctx context.Context, userID int64) {
	if err := s.cache.Delete(ctx, budgetsKey(userID)); err != nil {
		log.Printf("cache invalidate %s: %v", budgetsKey(userID), err)
	}
}

// invalidateReportsBounded сбрасывает отчёты пользователя со своим сроком invalidateTimeout.
func (s *cached) invalidateReportsBounded(ctx context.Context, userID int64) {
	ictx, cancel := invalidateContext(ctx)
	defer cancel()
	s.invalidateReports(ictx, userID)
}

// invalidateReports удаляет все кешированные отчёты. Данные уже записаны, поэтому сброс идёт и после отмены ctx
// запроса (ctx приходит из invalidateContext). Ошибка только логируется:
// в худшем случае отчёт отстаёт до истечения TTL.
func (s *cached) invalidateReports(ctx context.Context, userID int64) {
	prefix := userReportPrefix(userID)
	if err := s.cache.DeleteByPrefix(ctx, prefix); err != nil {
		log.Printf("cache invalidate %s*: %v", prefix, err)
	}
}

func (s *cached) ListBudgets(ctx context.Context, userID int64) ([]domain.Budget, error) {
	if err := domain.ValidateUserID(userID); err != nil {
		return nil, err
	}
	key := budgetsKey(userID)
	var hit []domain.Budget
	ok, healthy := s.lookup(ctx, key, &hit)
	if ok {
		for i := range hit {
			hit[i].UserID = userID // в JSON кеша владельца нет: он уже в ключе
		}
		return hit, nil
	}
	budgets, err := s.Service.ListBudgets(ctx, userID)
	if err != nil {
		return nil, err
	}
	if healthy {
		s.store(ctx, key, budgets)
	}
	return budgets, nil
}

func (s *cached) GetReportSummary(ctx context.Context, userID int64, from, to time.Time) (domain.ReportSummary, error) {
	if err := domain.ValidateUserID(userID); err != nil {
		return domain.ReportSummary{}, err
	}
	if err := validateInterval(from, to); err != nil {
		return domain.ReportSummary{}, err
	}
	key := reportKey(userID, from, to)
	var hit domain.ReportSummary
	if ok, healthy := s.lookup(ctx, key, &hit); ok {
		return hit, nil
	} else if !healthy {
		// кеш не ответил: считаем из базы и не тратим время на запись в него
		return s.Service.GetReportSummary(ctx, userID, from, to)
	}
	report, err := s.Service.GetReportSummary(ctx, userID, from, to)
	if err != nil {
		return domain.ReportSummary{}, err
	}
	s.store(ctx, key, report)
	return report, nil
}

// lookup читает ключ из кеша не дольше cacheOpTimeout. ok - попадание; healthy=false, если кеш не ответил (ошибка
// или таймаут): тогда запись результата в него не пробуют, чтобы недоступный Redis не задерживал ответ дважды.
func (s *cached) lookup(ctx context.Context, key string, dst any) (ok, healthy bool) {
	ctx, cancel := context.WithTimeout(ctx, cacheOpTimeout)
	defer cancel()
	ok, err := s.cache.GetJSON(ctx, key, dst)
	switch {
	case isDecodeError(err):
		// испорченное или несовместимое значение - промах: кеш жив, результат из базы перезапишет ключ
		log.Printf("cache decode error for %s, treating as miss: %v", key, err)
		return false, true
	case err != nil:
		log.Printf("cache error for %s, falling back to database: %v", key, err)
		return false, false
	case ok:
		log.Printf("cache hit %s", key)
		return true, true
	default:
		log.Printf("cache miss %s", key)
		return false, true
	}
}

// isDecodeError - ошибка разбора JSON из кеша (а не сети или таймаута).
func isDecodeError(err error) bool {
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	return errors.As(err, &syn) || errors.As(err, &typ) || errors.Is(err, io.ErrUnexpectedEOF)
}

func (s *cached) store(ctx context.Context, key string, v any) {
	ctx, cancel := context.WithTimeout(ctx, cacheOpTimeout)
	defer cancel()
	if err := s.cache.SetJSON(ctx, key, v, s.ttl); err != nil {
		log.Printf("cache set %s: %v", key, err)
	}
}
