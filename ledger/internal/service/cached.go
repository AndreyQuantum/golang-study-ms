package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

const (
	cacheTTL           = 30 * time.Second
	budgetsCachePrefix = "budgets:"
	reportKeyPrefix    = "report:summary:"
	// cacheOpTimeout ограничивает чтение и запись кеша в запросе: недоступный Redis не должен съедать таймаут запроса.
	cacheOpTimeout = 300 * time.Millisecond
	// cachePause - сколько кеш не используется после ошибки Redis: пока Redis недоступен, запросы идут сразу в базу,
	// а не ждут cacheOpTimeout каждый.
	cachePause = 2 * time.Second
)

// Виды кеша (метка cache в метриках) и результаты операций (метка result).
const (
	CacheReport  = "report"
	CacheBudgets = "budgets"

	ReadHit    = "hit"
	ReadMiss   = "miss"
	ReadError  = "error"
	ReadBypass = "bypass" // чтение пропущено: открыта пауза после ошибки

	WriteOK     = "ok"
	WriteError  = "error"
	WriteBypass = "bypass" // запись не пробовали: после неудачного чтения или из-за паузы
)

// CacheMetrics - счётчики кеша. Реализация на Prometheus лежит в internal/metrics, service о ней не знает.
type CacheMetrics interface {
	// Read считает чтение кеша (cache - CacheReport или CacheBudgets, result - Read*).
	Read(cache, result string)
	// Write считает запись в кеш (result - Write*).
	Write(cache, result string)
	// InvalidationError: запись не смогла поднять ревизию пользователя (транзакция откатана).
	InvalidationError()
	// RevisionReadError: ревизию прочитать не удалось, ответ отдан из базы без кеша.
	RevisionReadError()
}

type nopMetrics struct{}

func (nopMetrics) Read(string, string)  {}
func (nopMetrics) Write(string, string) {}
func (nopMetrics) InvalidationError()   {}
func (nopMetrics) RevisionReadError()   {}

// Cache - хранилище JSON с TTL (в проде Redis). Если оно недоступно, сервис работает без него.
type Cache interface {
	GetJSON(ctx context.Context, key string, dst any) (bool, error)
	SetJSON(ctx context.Context, key string, v any, ttl time.Duration) error
}

type cached struct {
	Service
	cache   Cache
	revs    domain.RevisionRepository
	ttl     time.Duration
	metrics CacheMetrics
	now     func() time.Time
	// pausedUntil - момент (UnixNano), до которого кеш не используется после ошибки; 0 - пауза не открывалась.
	// Состояние локально для реплики и безопасно для горутин.
	pausedUntil atomic.Int64
}

// CachedOption настраивает декоратор кеша.
type CachedOption func(*cached)

// WithMetrics подключает счётчики кеша; по умолчанию они ничего не делают.
func WithMetrics(m CacheMetrics) CachedOption {
	return func(c *cached) {
		if m != nil {
			c.metrics = m
		}
	}
}

// WithClock подменяет часы паузы после ошибки (для тестов).
func WithClock(now func() time.Time) CachedOption {
	return func(c *cached) { c.now = now }
}

// NewCached кеширует отчёт (ключ report:summary:<user>:r<ревизия>:<from>:<to>) и список бюджетов
// (ключ budgets:<user>:r<ревизия>) на 30 секунд.
//
// Сброс кеша - через ревизию пользователя, а не удалением ключей. Ревизия лежит в PostgreSQL и растёт в той же транзакции,
// что и запись (SetBudget, AddTransaction, импорт). Читатель сначала берёт ревизию N, потом считает отчёт, поэтому значение
// под ключом rN не старее ревизии N. Любая запись после этого коммитит N+1, и все реплики сразу читают другой ключ.
// Запоздавший SET под старой ревизией никто не прочитает, он истечёт по TTL. Запись Redis не трогает вообще,
// поэтому его сбой ничего не ломает, а схема не использует ни SCAN, ни многоключевые команды и работает с Redis Cluster.
//
// Ошибки Redis только логируются и считаются в метриках, запрос берётся из inner. После ошибки на cachePause кеш
// не используется. Остальные методы проксируются.
func NewCached(inner Service, c Cache, revs domain.RevisionRepository, opts ...CachedOption) Service {
	s := &cached{Service: inner, cache: c, revs: revs, ttl: cacheTTL, metrics: nopMetrics{}, now: time.Now}
	for _, o := range opts {
		o(s)
	}
	return s
}

func reportKey(userID int64, rev int64, from, to time.Time) string {
	return reportKeyPrefix + strconv.FormatInt(userID, 10) + ":r" + strconv.FormatInt(rev, 10) + ":" +
		from.UTC().Format(dateLayout) + ":" + to.UTC().Format(dateLayout)
}

func budgetsKey(userID int64, rev int64) string {
	return budgetsCachePrefix + strconv.FormatInt(userID, 10) + ":r" + strconv.FormatInt(rev, 10)
}

// Записи Redis не трогают: новая ревизия делает старые ключи недостижимыми. Декоратор только считает ошибки Bump.

func (s *cached) SetBudget(ctx context.Context, userID int64, b domain.Budget) error {
	err := s.Service.SetBudget(ctx, userID, b)
	s.countRevisionError(ctx, err)
	return err
}

func (s *cached) AddTransaction(ctx context.Context, userID int64, tx domain.Transaction) (domain.Transaction, error) {
	saved, err := s.Service.AddTransaction(ctx, userID, tx)
	s.countRevisionError(ctx, err)
	if err != nil {
		return domain.Transaction{}, err
	}
	return saved, nil
}

func (s *cached) ImportTransactions(ctx context.Context, userID int64, txs []domain.Transaction, workers int) (domain.ImportSummary, error) {
	summary, err := s.Service.ImportTransactions(ctx, userID, txs, workers)
	s.countImportRevisionErrors(ctx, summary, err)
	return summary, err
}

func (s *cached) ImportTransactionsCSV(ctx context.Context, userID int64, data []byte, workers int) (domain.ImportSummary, error) {
	summary, err := s.Service.ImportTransactionsCSV(ctx, userID, data, workers)
	s.countImportRevisionErrors(ctx, summary, err)
	return summary, err
}

// ExportTransactionsCSV кеш не использует.
func (s *cached) ExportTransactionsCSV(ctx context.Context, userID int64) ([]byte, error) {
	return s.Service.ExportTransactionsCSV(ctx, userID)
}

// countRevisionError считает запись, не поднявшую ревизию: транзакция откатана, устаревшего кеша не остаётся.
// Отмена и дедлайн запроса клиента - не сбой хранилища: запись параллельных транзакций одного пользователя ждёт друг друга
// на строке ревизии, и дедлайн gRPC как раз истекает внутри Bump. Такие ошибки метрику не загрязняют.
func (s *cached) countRevisionError(ctx context.Context, err error) {
	if errors.Is(err, ErrRevisionBump) && !clientGone(ctx, err) {
		s.metrics.InvalidationError()
		slog.Warn("cache revision bump failed, write rolled back", "err", err)
	}
}

// countImportRevisionErrors считает каждую строку импорта, отклонённую из-за Bump (они лежат в сводке).
func (s *cached) countImportRevisionErrors(ctx context.Context, summary domain.ImportSummary, err error) {
	s.countRevisionError(ctx, err)
	for _, e := range summary.Errors {
		s.countRevisionError(ctx, e.Err)
	}
}

// clientGone: запрос отменён или истёк его дедлайн (сам ctx или причина в цепочке ошибок).
func clientGone(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (s *cached) ListBudgets(ctx context.Context, userID int64) ([]domain.Budget, error) {
	if err := domain.ValidateUserID(userID); err != nil {
		return nil, err
	}
	if s.bypassPaused(CacheBudgets) {
		return s.Service.ListBudgets(ctx, userID)
	}
	rev, ok := s.revision(ctx, userID)
	if !ok {
		return s.Service.ListBudgets(ctx, userID)
	}
	key := budgetsKey(userID, rev)
	var hit []domain.Budget
	found, healthy := s.lookup(ctx, CacheBudgets, key, &hit)
	if found {
		for i := range hit {
			hit[i].UserID = userID // в JSON кеша владельца нет: он уже в ключе
		}
		return hit, nil
	}
	budgets, err := s.Service.ListBudgets(ctx, userID)
	if err != nil {
		return nil, err
	}
	s.store(ctx, CacheBudgets, key, budgets, healthy)
	return budgets, nil
}

func (s *cached) GetReportSummary(ctx context.Context, userID int64, from, to time.Time) (domain.ReportSummary, error) {
	if err := domain.ValidateUserID(userID); err != nil {
		return domain.ReportSummary{}, err
	}
	if err := validateInterval(from, to); err != nil {
		return domain.ReportSummary{}, err
	}
	if s.bypassPaused(CacheReport) {
		return s.Service.GetReportSummary(ctx, userID, from, to)
	}
	// ревизия читается до расчёта отчёта: значение под ключом rN не старее N
	rev, ok := s.revision(ctx, userID)
	if !ok {
		return s.Service.GetReportSummary(ctx, userID, from, to)
	}
	key := reportKey(userID, rev, from, to)
	var hit domain.ReportSummary
	found, healthy := s.lookup(ctx, CacheReport, key, &hit)
	if found {
		return hit, nil
	}
	report, err := s.Service.GetReportSummary(ctx, userID, from, to)
	if err != nil {
		return domain.ReportSummary{}, err
	}
	s.store(ctx, CacheReport, key, report, healthy)
	return report, nil
}

// revision читает ревизию пользователя из базы. При ошибке кеш не используется: ответ берётся из inner.
// Ошибка из-за отмены запроса клиентом сбоем хранилища не считается.
func (s *cached) revision(ctx context.Context, userID int64) (int64, bool) {
	rev, err := s.revs.Get(ctx, userID)
	if err != nil {
		if ctx.Err() == nil {
			s.metrics.RevisionReadError()
			slog.Warn("cache: read user revision failed, serving from database", "user", userID, "err", err)
		}
		return 0, false
	}
	return rev, true
}

// bypassPaused: пока открыта пауза после ошибки Redis, кеш не используется вовсе, и ревизию из базы тоже не читаем,
// чтобы не добавлять PostgreSQL лишний запрос как раз тогда, когда на него идут все чтения. Чтение и запись
// считаются как bypass.
func (s *cached) bypassPaused(kind string) bool {
	if !s.paused() {
		return false
	}
	s.metrics.Read(kind, ReadBypass)
	s.metrics.Write(kind, WriteBypass)
	return true
}

// paused сообщает, что после недавней ошибки Redis кеш не используется.
func (s *cached) paused() bool {
	return s.now().UnixNano() < s.pausedUntil.Load()
}

// openPause открывает паузу после ошибки Redis; Warn пишется один раз при открытии, а не на каждый запрос.
func (s *cached) openPause(key string, err error) {
	now := s.now()
	if now.UnixNano() < s.pausedUntil.Load() {
		return // уже открыта другим запросом
	}
	s.pausedUntil.Store(now.Add(cachePause).UnixNano())
	slog.Warn("cache: Redis error, cache disabled for a while", "pause", cachePause, "key", key, "err", err)
}

// lookup читает ключ из кеша не дольше cacheOpTimeout. found - попадание; healthy=false, если кеш не ответил (ошибка,
// таймаут или пауза): тогда запись результата в него не пробуют, чтобы недоступный Redis не задерживал ответ дважды.
func (s *cached) lookup(ctx context.Context, kind, key string, dst any) (found, healthy bool) {
	if s.paused() {
		s.metrics.Read(kind, ReadBypass)
		return false, false
	}
	cctx, cancel := context.WithTimeout(ctx, cacheOpTimeout)
	defer cancel()
	found, err := s.cache.GetJSON(cctx, key, dst)
	switch {
	case isDecodeError(err):
		// испорченное или несовместимое значение - промах: кеш жив, результат из базы перезапишет ключ
		s.metrics.Read(kind, ReadError)
		slog.Warn("cache: decode error, treating as miss", "key", key, "err", err)
		return false, true
	case err != nil && ctx.Err() != nil:
		// клиент отменил запрос или истёк его дедлайн: Redis тут ни при чём, ошибкой кеша это не считаем
		s.metrics.Read(kind, ReadBypass)
		slog.Debug("cache: read interrupted by request context", "key", key, "err", err)
		return false, false
	case err != nil:
		s.metrics.Read(kind, ReadError)
		slog.Warn("cache: read error, falling back to database", "key", key, "err", err)
		s.openPause(key, err)
		return false, false
	case found:
		s.metrics.Read(kind, ReadHit)
		slog.Debug("cache hit", "key", key)
		return true, true
	default:
		s.metrics.Read(kind, ReadMiss)
		slog.Debug("cache miss", "key", key)
		return false, true
	}
}

// isDecodeError - ошибка разбора JSON из кеша (а не сети или таймаута).
func isDecodeError(err error) bool {
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	return errors.As(err, &syn) || errors.As(err, &typ) || errors.Is(err, io.ErrUnexpectedEOF)
}

// store пишет результат в кеш; healthy=false (чтение не удалось или пауза) - запись не пробуется.
func (s *cached) store(ctx context.Context, kind, key string, v any, healthy bool) {
	if !healthy || s.paused() {
		s.metrics.Write(kind, WriteBypass)
		return
	}
	if ctx.Err() != nil { // запрос уже отменён: SET с отменённым ctx упал бы без вины Redis
		s.metrics.Write(kind, WriteBypass)
		slog.Debug("cache: write skipped, request context done", "key", key)
		return
	}
	cctx, cancel := context.WithTimeout(ctx, cacheOpTimeout)
	defer cancel()
	if err := s.cache.SetJSON(cctx, key, v, s.ttl); err != nil {
		if ctx.Err() != nil { // отмена во время SET
			s.metrics.Write(kind, WriteBypass)
			slog.Debug("cache: write interrupted by request context", "key", key, "err", err)
			return
		}
		s.metrics.Write(kind, WriteError)
		slog.Warn("cache: write error", "key", key, "err", err)
		s.openPause(key, err)
		return
	}
	s.metrics.Write(kind, WriteOK)
}
