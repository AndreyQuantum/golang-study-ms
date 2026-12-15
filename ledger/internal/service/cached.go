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
	// CacheState сообщает состояние кеша при каждом переходе (State*).
	CacheState(state int)
	// Probe считает пробный запрос после паузы (result - Probe*).
	Probe(result string)
	// CacheOp - длительность выполненной операции с Redis (cache - CacheReport или CacheBudgets, op - OpGet или OpSet),
	// включая ошибки и таймауты. Пропущенные (bypass) операции не считаются.
	CacheOp(cache, op string, d time.Duration)
	// RevisionRead - длительность чтения ревизии из PostgreSQL.
	RevisionRead(d time.Duration)
	// Source - длительность успешного расчёта из базы через inner (при промахе или в обход кеша).
	Source(cache string, d time.Duration)
}

// Состояния кеша (значение gauge) и результаты пробного запроса (метка result), метка op операций Redis.
const (
	StateClosed  = 0 // кеш работает
	StateOpen    = 1 // пауза после ошибки Redis
	StateProbing = 2 // пауза истекла, идёт один пробный запрос

	ProbeOK      = "ok"      // Redis ответил (попадание, промах или ошибка разбора): кеш снова работает
	ProbeError   = "error"   // ошибка Redis или таймаут: пауза началась заново
	ProbeAborted = "aborted" // вердикта нет (отмена клиентом, сбой до обращения к Redis): слот пробы свободен

	OpGet = "get"
	OpSet = "set"
)

type nopMetrics struct{}

func (nopMetrics) Read(string, string)  {}
func (nopMetrics) Write(string, string) {}
func (nopMetrics) InvalidationError()   {}
func (nopMetrics) RevisionReadError()   {}

func (nopMetrics) CacheState(int)                        {}
func (nopMetrics) Probe(string)                          {}
func (nopMetrics) CacheOp(string, string, time.Duration) {}
func (nopMetrics) RevisionRead(time.Duration)            {}
func (nopMetrics) Source(string, time.Duration)          {}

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
	// budgets: кеш списка бюджетов включён (WithBudgetsCache). По умолчанию выключен: ListBudgets идёт прямо в inner.
	budgets bool
	// Состояние локально для реплики и безопасно для горутин, мьютекса на горячем пути нет.
	// closed: pausedUntil == 0. open: pausedUntil != 0 и момент ещё не наступил. После этого момента первый запрос,
	// выигравший CAS по probing, становится пробным (probing), остальные идут в обход, пока проба не вынесет вердикт.
	//
	// pausedUntil - момент (UnixNano), до которого кеш не используется после ошибки; 0 - кеш закрыт для паузы (работает).
	pausedUntil atomic.Int64
	// probing - пробный запрос идёт прямо сейчас.
	probing atomic.Bool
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

// WithBudgetsCache включает кеш списка бюджетов (ключ budgets:<user>:r<ревизия>). По умолчанию он выключен: замер
// (README, раздел Redis, «Измерение») показал, что на текущих объёмах путь попадания (ревизия из PostgreSQL + GET) не быстрее
// самого списка из базы. Выключенный кеш бюджетов не читает ревизию и не обращается к Redis.
func WithBudgetsCache(on bool) CachedOption {
	return func(c *cached) { c.budgets = on }
}

// NewCached кеширует отчёт (ключ report:summary:<user>:r<ревизия>:<from>:<to>) на 30 секунд, а при WithBudgetsCache(true)
// и список бюджетов (ключ budgets:<user>:r<ревизия>).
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

func budgetsKey(userID int64, rev int64) string {
	return budgetsCachePrefix + strconv.FormatInt(userID, 10) + ":r" + strconv.FormatInt(rev, 10)
}

func reportKey(userID int64, rev int64, from, to time.Time) string {
	return reportKeyPrefix + strconv.FormatInt(userID, 10) + ":r" + strconv.FormatInt(rev, 10) + ":" +
		from.UTC().Format(dateLayout) + ":" + to.UTC().Format(dateLayout)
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

// ListBudgets: при выключенном кеше бюджетов (по умолчанию) вызов идёт прямо в inner, без чтения ревизии и Redis.
// При включённом работает так же, как кеш отчёта: ревизия до расчёта, ключ budgets:<user>:r<ревизия>.
func (s *cached) ListBudgets(ctx context.Context, userID int64) ([]domain.Budget, error) {
	if !s.budgets {
		return s.Service.ListBudgets(ctx, userID)
	}
	if err := domain.ValidateUserID(userID); err != nil {
		return nil, err
	}
	g := s.admit(CacheBudgets)
	defer g.end()
	compute := func() ([]domain.Budget, error) { return s.Service.ListBudgets(ctx, userID) }
	if g.bypass {
		return source(s, CacheBudgets, compute)
	}
	rev, ok := s.revision(ctx, userID)
	if !ok {
		return source(s, CacheBudgets, compute)
	}
	key := budgetsKey(userID, rev)
	var hit []domain.Budget
	found, healthy := s.lookup(ctx, g, CacheBudgets, key, &hit)
	if found {
		for i := range hit {
			hit[i].UserID = userID // в JSON кеша владельца нет: он уже в ключе
		}
		return hit, nil
	}
	budgets, err := source(s, CacheBudgets, compute)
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
	g := s.admit(CacheReport)
	defer g.end()
	compute := func() (domain.ReportSummary, error) { return s.Service.GetReportSummary(ctx, userID, from, to) }
	if g.bypass {
		return source(s, CacheReport, compute)
	}
	// ревизия читается до расчёта отчёта: значение под ключом rN не старее N
	rev, ok := s.revision(ctx, userID)
	if !ok {
		return source(s, CacheReport, compute)
	}
	key := reportKey(userID, rev, from, to)
	var hit domain.ReportSummary
	found, healthy := s.lookup(ctx, g, CacheReport, key, &hit)
	if found {
		return hit, nil
	}
	report, err := source(s, CacheReport, compute)
	if err != nil {
		return domain.ReportSummary{}, err
	}
	s.store(ctx, CacheReport, key, report, healthy)
	return report, nil
}

// revision читает ревизию пользователя из базы. При ошибке кеш не используется: ответ берётся из inner.
// Ошибка из-за отмены запроса клиентом сбоем хранилища не считается.
func (s *cached) revision(ctx context.Context, userID int64) (int64, bool) {
	start := time.Now()
	rev, err := s.revs.Get(ctx, userID)
	s.metrics.RevisionRead(time.Since(start))
	if err != nil {
		if ctx.Err() == nil {
			s.metrics.RevisionReadError()
			slog.Warn("cache: read user revision failed, serving from database", "user", userID, "err", err)
		}
		return 0, false
	}
	return rev, true
}

// source считает ответ из базы через inner и замеряет время успешных вызовов.
func source[T any](s *cached, kind string, f func() (T, error)) (T, error) {
	start := time.Now()
	v, err := f()
	if err == nil {
		s.metrics.Source(kind, time.Since(start))
	}
	return v, err
}

// gate - допуск одного запроса к кешу. bypass: кеш не используется (пауза или идёт чужая проба), ревизию из базы
// не читаем, чтобы не добавлять PostgreSQL лишний запрос как раз тогда, когда на него идут все чтения. Чтение и запись
// считаются как bypass. probe: запрос выиграл право проверить Redis после паузы.
type gate struct {
	s       *cached
	probe   bool
	bypass  bool
	settled bool // проба вынесла вердикт
}

// admit решает, как запрос работает с кешем. Если пауза истекла, ровно один запрос (выигравший CAS) становится пробным.
func (s *cached) admit(kind string) *gate {
	g := &gate{s: s}
	until := s.pausedUntil.Load()
	switch {
	case until == 0:
		return g // кеш работает
	case s.now().UnixNano() < until:
		g.bypass = true // пауза
	case !s.probing.CompareAndSwap(false, true):
		g.bypass = true // пауза истекла, но пробный запрос уже идёт
	case s.pausedUntil.Load() == 0 || s.now().UnixNano() < s.pausedUntil.Load():
		// пока выигрывали CAS, другая проба закрыла кеш или открыла паузу заново: этот запрос лишний
		s.probing.Store(false)
		g.bypass = s.pausedUntil.Load() != 0
	default:
		g.probe = true
		s.metrics.CacheState(StateProbing)
	}
	if g.bypass {
		s.metrics.Read(kind, ReadBypass)
		s.metrics.Write(kind, WriteBypass)
	}
	return g
}

// end освобождает слот пробы всегда (defer): иначе кеш остался бы закрытым навсегда. Если вердикта не было
// (отмена клиентом, сбой до обращения к Redis), пауза не продлевается и состояние возвращается в open.
func (g *gate) end() {
	if !g.probe {
		return
	}
	if !g.settled {
		g.s.metrics.Probe(ProbeAborted)
		g.s.metrics.CacheState(StateOpen)
	}
	g.s.probing.Store(false)
}

// verdict выносит вердикт пробы: ok - кеш снова работает, иначе пауза начинается заново (openPause).
func (g *gate) verdict(key string, err error) {
	if !g.probe || g.settled {
		return
	}
	g.settled = true
	if err == nil {
		g.s.pausedUntil.Store(0)
		g.s.metrics.Probe(ProbeOK)
		g.s.metrics.CacheState(StateClosed)
		slog.Info("cache: probe succeeded, cache enabled again")
		return
	}
	g.s.metrics.Probe(ProbeError)
	g.s.openPause(key, err, true)
}

// openPause открывает паузу после ошибки Redis; Warn пишется один раз при открытии, а не на каждый запрос.
// Ошибка обычного запроса не продлевает уже открытую паузу и не перебивает идущую пробу (probe - вердикт самой пробы).
func (s *cached) openPause(key string, err error, probe bool) {
	now := s.now()
	until := s.pausedUntil.Load()
	if !probe && until != 0 && (s.probing.Load() || now.UnixNano() < until) {
		return // уже открыта другим запросом или проба ещё не вынесла вердикт; после вердикта ok (until == 0) ошибка открывает паузу
	}
	s.pausedUntil.Store(now.Add(cachePause).UnixNano())
	s.metrics.CacheState(StateOpen)
	slog.Warn("cache: Redis error, cache disabled for a while", "pause", cachePause, "key", key, "err", err)
}

// lookup читает ключ из кеша не дольше cacheOpTimeout. found - попадание; healthy=false, если кеш не ответил (ошибка,
// таймаут или пауза): тогда запись результата в него не пробуют, чтобы недоступный Redis не задерживал ответ дважды.
// Для пробного запроса результат чтения - вердикт.
func (s *cached) lookup(ctx context.Context, g *gate, kind, key string, dst any) (found, healthy bool) {
	if !g.probe && s.pausedUntil.Load() != 0 { // пауза открылась, пока запрос шёл
		s.metrics.Read(kind, ReadBypass)
		return false, false
	}
	cctx, cancel := context.WithTimeout(ctx, cacheOpTimeout)
	defer cancel()
	start := time.Now()
	found, err := s.cache.GetJSON(cctx, key, dst)
	s.metrics.CacheOp(kind, OpGet, time.Since(start))
	switch {
	case isDecodeError(err):
		// испорченное или несовместимое значение - промах: кеш жив, результат из базы перезапишет ключ
		g.verdict(key, nil)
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
		if g.probe {
			g.verdict(key, err) // Warn об ошибке пробы и новой паузе пишет openPause, один раз
		} else {
			slog.Warn("cache: read error, falling back to database", "key", key, "err", err)
			s.openPause(key, err, false)
		}
		return false, false
	case found:
		g.verdict(key, nil)
		s.metrics.Read(kind, ReadHit)
		slog.Debug("cache hit", "key", key)
		return true, true
	default:
		g.verdict(key, nil)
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
	if !healthy || s.pausedUntil.Load() != 0 {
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
	start := time.Now()
	err := s.cache.SetJSON(cctx, key, v, s.ttl)
	s.metrics.CacheOp(kind, OpSet, time.Since(start))
	if err != nil {
		if ctx.Err() != nil { // отмена во время SET
			s.metrics.Write(kind, WriteBypass)
			slog.Debug("cache: write interrupted by request context", "key", key, "err", err)
			return
		}
		s.metrics.Write(kind, WriteError)
		slog.Warn("cache: write error", "key", key, "err", err)
		s.openPause(key, err, false)
		return
	}
	s.metrics.Write(kind, WriteOK)
}
