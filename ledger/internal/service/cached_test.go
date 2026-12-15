package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/memory"
)

type fakeCache struct {
	mu     sync.Mutex
	data   map[string][]byte
	ttls   map[string]time.Duration
	getErr error
	setErr error
	gets   int
	sets   int
	setKey []string // ключи SetJSON по порядку
}

func newFakeCache() *fakeCache {
	return &fakeCache{data: map[string][]byte{}, ttls: map[string]time.Duration{}}
}

func (f *fakeCache) GetJSON(_ context.Context, key string, dst any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	if f.getErr != nil {
		return false, f.getErr
	}
	raw, ok := f.data[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

func (f *fakeCache) SetJSON(_ context.Context, key string, v any, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets++
	f.setKey = append(f.setKey, key)
	if f.setErr != nil {
		return f.setErr
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f.data[key] = raw
	f.ttls[key] = ttl
	return nil
}

func (f *fakeCache) has(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.data[key]
	return ok
}

func (f *fakeCache) ops() (gets, sets int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets, f.sets
}

func (f *fakeCache) setErrTo(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setErr = err
}

func (f *fakeCache) getErrTo(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getErr = err
}

// fakeMetrics считает вызовы CacheMetrics.
type fakeMetrics struct {
	mu            sync.Mutex
	reads, writes map[string]int // ключ "<cache>/<result>"
	invalidations int
	revErrors     int
	state         []int          // переходы состояния кеша по порядку
	probes        map[string]int // результаты проб
	ops           map[string]int // ключ "<cache>/<op>": число замеров CacheOp
	opTotal       time.Duration
	revReads      int
	sources       map[string]int // ключ - вид кеша: число замеров Source
}

func newFakeMetrics() *fakeMetrics {
	return &fakeMetrics{reads: map[string]int{}, writes: map[string]int{}, probes: map[string]int{}, ops: map[string]int{}, sources: map[string]int{}}
}

func (m *fakeMetrics) Read(cache, result string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads[cache+"/"+result]++
}

func (m *fakeMetrics) Write(cache, result string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes[cache+"/"+result]++
}

func (m *fakeMetrics) InvalidationError() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.invalidations++
}

func (m *fakeMetrics) RevisionReadError() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revErrors++
}

func (m *fakeMetrics) CacheState(state int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = append(m.state, state)
}

func (m *fakeMetrics) Probe(result string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.probes[result]++
}

func (m *fakeMetrics) CacheOp(cache, op string, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ops[cache+"/"+op]++
	m.opTotal += d
}

func (m *fakeMetrics) RevisionRead(time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revReads++
}

func (m *fakeMetrics) Source(cache string, _ time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sources[cache]++
}

func (m *fakeMetrics) probe(result string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.probes[result]
}

func (m *fakeMetrics) op(cache, op string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ops[cache+"/"+op]
}

func (m *fakeMetrics) revisionReads() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.revReads
}

func (m *fakeMetrics) states() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]int(nil), m.state...)
}

func (m *fakeMetrics) read(cache, result string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads[cache+"/"+result]
}

func (m *fakeMetrics) write(cache, result string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writes[cache+"/"+result]
}

// fakeClock - управляемые часы паузы после ошибки.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// stack - сервис на хранилище в памяти вместе с репозиторием ревизий, который читает декоратор.
type stack struct {
	st   *memory.Store
	svc  Service
	revs domain.RevisionRepository
}

func newStack() stack {
	st := memory.New()
	return stack{st: st, svc: New(st.Repos(), st), revs: st.Repos().Revisions}
}

func seededStack(t *testing.T) stack {
	t.Helper()
	s := newStack()
	for _, tx := range []domain.Transaction{
		{Amount: 100.10, Category: "food", Date: day(10, 1)},
		{Amount: 50.20, Category: "food", Date: day(10, 10)},
		{Amount: 30, Category: "transport", Date: day(10, 5)},
		{Amount: 999, Category: "food", Date: day(9, 30)},
		{Amount: 999, Category: "health", Date: day(10, 11)},
	} {
		_, err := s.svc.AddTransaction(context.Background(), testUser, tx)
		require.NoError(t, err)
	}
	return s
}

// cached оборачивает сервис стека декоратором; inner можно подменить (счётчики, задержки).
func (s stack) cached(inner Service, c Cache, opts ...CachedOption) Service {
	return newCachedBudgets(inner, c, s.revs, opts...)
}

// newCachedBudgets - NewCached с включённым кешем бюджетов: большинство тестов проверяют оба вида кеша.
// Выключенный режим (по умолчанию) проверяют TestCachedListBudgetsBypassesCache и тесты через NewCached напрямую.
func newCachedBudgets(inner Service, c Cache, revs domain.RevisionRepository, opts ...CachedOption) Service {
	return NewCached(inner, c, revs, append([]CachedOption{WithBudgetsCache(true)}, opts...)...)
}

// rev - текущая ревизия пользователя в хранилище.
func (s stack) rev(t *testing.T, userID int64) int64 {
	t.Helper()
	r, err := s.revs.Get(context.Background(), userID)
	require.NoError(t, err)
	return r
}

// failingGetRevisions - Get ревизий всегда падает.
type failingGetRevisions struct {
	domain.RevisionRepository
	err error
}

func (f failingGetRevisions) Get(context.Context, int64) (int64, error) { return 0, f.err }

type countingService struct {
	Service
	budgetCalls int
	reportCalls int
}

func (c *countingService) ListBudgets(ctx context.Context, userID int64) ([]domain.Budget, error) {
	c.budgetCalls++
	return c.Service.ListBudgets(ctx, userID)
}

func (c *countingService) GetReportSummary(ctx context.Context, userID int64, from, to time.Time) (domain.ReportSummary, error) {
	c.reportCalls++
	return c.Service.GetReportSummary(ctx, userID, from, to)
}

// syncBuffer - буфер лога, безопасный для записи из нескольких горутин.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLog перехватывает slog с уровнем Debug: hit/miss пишутся в Debug, ошибки кеша - в Warn.
func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return buf
}

func TestCachedReportSummaryMissThenHit(t *testing.T) {
	buf := captureLog(t)
	fc := newFakeCache()
	m := newFakeMetrics()
	stk := seededStack(t)
	inner := &countingService{Service: stk.svc}
	s := stk.cached(inner, fc, WithMetrics(m))
	ctx := context.Background()

	first, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	second, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)

	key := "report:summary:1:r5:2026-10-01:2026-10-10"
	assert.Equal(t, first, second)
	assert.Equal(t, 1, inner.reportCalls)
	assert.Equal(t, 30*time.Second, fc.ttls[key])
	assert.Contains(t, buf.String(), `msg="cache miss" key=`+key)
	assert.Contains(t, buf.String(), `msg="cache hit" key=`+key)
	assert.Equal(t, 1, m.read(CacheReport, ReadMiss))
	assert.Equal(t, 1, m.read(CacheReport, ReadHit))
	assert.Equal(t, 1, m.write(CacheReport, WriteOK))
}

func TestCachedHitAndMissAreDebugLevel(t *testing.T) {
	buf := &syncBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(old) })
	stk := seededStack(t)
	s := stk.cached(stk.svc, newFakeCache())

	for range 2 {
		_, err := s.GetReportSummary(context.Background(), testUser, day(10, 1), day(10, 10))
		require.NoError(t, err)
	}
	assert.NotContains(t, buf.String(), "cache hit")
	assert.NotContains(t, buf.String(), "cache miss", "на уровне Info hit/miss не пишутся")
}

func TestCachedKeyContainsUserAndRevision(t *testing.T) {
	assert.Equal(t, "report:summary:7:r12:2026-10-01:2026-10-31", reportKey(7, 12, day(10, 1), day(10, 31)))
	assert.Equal(t, "budgets:7:r12", budgetsKey(7, 12))
	// ключи разных ревизий и пользователей не пересекаются, в том числе у 1 и 12
	assert.NotEqual(t, budgetsKey(1, 21), budgetsKey(12, 1))
	assert.NotEqual(t, reportKey(1, 2, day(10, 1), day(10, 2)), reportKey(1, 3, day(10, 1), day(10, 2)))
}

func TestCachedReportSummaryKeyPerInterval(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	stk := seededStack(t)
	inner := &countingService{Service: stk.svc}
	s := stk.cached(inner, fc)
	ctx := context.Background()

	_, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	_, err = s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)

	assert.Equal(t, 2, inner.reportCalls)
	assert.Len(t, fc.data, 2)
}

// TestCachedListBudgetsBypassesCache: кеш бюджетов по умолчанию выключен (WithBudgetsCache не задан, README, «Измерение»):
// ListBudgets идёт прямо в inner, без чтения ревизии и без обращений к Redis, а новый лимит виден сразу.
// WithBudgetsCache(false) ведёт себя так же.
func TestCachedListBudgetsBypassesCache(t *testing.T) {
	for name, opts := range map[string][]CachedOption{"по умолчанию": nil, "явно выключен": {WithBudgetsCache(false)}} {
		t.Run(name, func(t *testing.T) {
			captureLog(t)
			fc := newFakeCache()
			m := newFakeMetrics()
			stk := newStack()
			inner := &countingService{Service: stk.svc}
			revs := &countingRevisions{RevisionRepository: stk.revs}
			s := NewCached(inner, fc, revs, append([]CachedOption{WithMetrics(m)}, opts...)...)
			ctx := context.Background()

			require.NoError(t, s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))
			for range 2 {
				got, err := s.ListBudgets(ctx, testUser)
				require.NoError(t, err)
				assert.Equal(t, []domain.Budget{{UserID: testUser, Category: "food", Limit: 100}}, got)
			}
			assert.Equal(t, 2, inner.budgetCalls, "каждый вызов идёт в inner")
			assert.Zero(t, revs.gets, "ревизия не читается")
			gets, sets := fc.ops()
			assert.Zero(t, gets+sets, "Redis не трогается")
			assert.Zero(t, m.read(CacheBudgets, ReadMiss)+m.read(CacheBudgets, ReadBypass)+m.read(CacheBudgets, ReadHit))

			require.NoError(t, s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 200}))
			got, err := s.ListBudgets(ctx, testUser)
			require.NoError(t, err)
			assert.Equal(t, []domain.Budget{{UserID: testUser, Category: "food", Limit: 200}}, got, "новый лимит виден сразу")

			_, err = s.ListBudgets(ctx, 0)
			assert.Error(t, err, "идентификатор пользователя проверяет inner")
		})
	}
}

func TestCachedListBudgetsAndRevision(t *testing.T) {
	buf := captureLog(t)
	fc := newFakeCache()
	stk := newStack()
	inner := &countingService{Service: stk.svc}
	s := stk.cached(inner, fc)
	ctx := context.Background()

	require.NoError(t, s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))

	got, err := s.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	assert.Equal(t, []domain.Budget{{UserID: testUser, Category: "food", Limit: 100}}, got)
	_, err = s.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	assert.Equal(t, 1, inner.budgetCalls)
	assert.Contains(t, buf.String(), `msg="cache hit" key=budgets:1:r1`)
	assert.Equal(t, 30*time.Second, fc.ttls["budgets:1:r1"])

	require.NoError(t, s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 200}))

	got, err = s.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	assert.Equal(t, []domain.Budget{{UserID: testUser, Category: "food", Limit: 200}}, got)
	assert.Equal(t, 2, inner.budgetCalls)
	assert.True(t, fc.has("budgets:1:r2"))
}

func TestCachedFailedSetBudgetDoesNotChangeRevision(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	stk := newStack()
	s := stk.cached(stk.svc, fc)

	err := s.SetBudget(context.Background(), testUser, domain.Budget{Category: "", Limit: 1})
	require.Error(t, err)
	assert.Zero(t, stk.rev(t, testUser))
	gets, sets := fc.ops()
	assert.Zero(t, gets+sets)
}

func TestCachedDegradesWhenCacheFails(t *testing.T) {
	buf := captureLog(t)
	fc := newFakeCache()
	boom := errors.New("redis down")
	fc.getErr, fc.setErr = boom, boom
	m := newFakeMetrics()
	clock := newFakeClock()
	stk := seededStack(t)
	inner := &countingService{Service: stk.svc}
	s := stk.cached(inner, fc, WithMetrics(m), WithClock(clock.Now))
	ctx := context.Background()

	require.NoError(t, s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 1000}))

	budgets, err := s.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	assert.Len(t, budgets, 1)

	clock.Advance(cachePause) // пауза после первой ошибки истекла: Redis пробуется снова
	report, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.Equal(t, 180.30, report.Total)
	assert.Contains(t, buf.String(), "redis down")
	assert.Contains(t, buf.String(), "falling back to database")
	assert.Equal(t, 1, m.read(CacheBudgets, ReadError))
	assert.Equal(t, 1, m.read(CacheReport, ReadError))
	assert.Equal(t, 1, m.write(CacheReport, WriteBypass), "после неудачного чтения запись не пробуется")
	assert.Equal(t, 1, m.write(CacheBudgets, WriteBypass))

	clock.Advance(cachePause)
	_, err = s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.Equal(t, 2, inner.reportCalls)
	_, sets := fc.ops()
	assert.Zero(t, sets, "запись в недоступный кеш не пробуется")
}

func TestCachedPassesThroughTransactions(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	stk := newStack()
	s := stk.cached(stk.svc, fc)
	ctx := context.Background()

	saved, err := s.AddTransaction(ctx, testUser, domain.Transaction{Amount: 5, Category: "x", Date: day(10, 1)})
	require.NoError(t, err)
	assert.Equal(t, 1, saved.ID)
	list, err := s.ListTransactions(ctx, testUser)
	require.NoError(t, err)
	assert.Len(t, list, 1)
	gets, sets := fc.ops()
	assert.Zero(t, gets+sets, "транзакции кеш не трогают")
}

func TestCachedInvalidIntervalSkipsCache(t *testing.T) {
	buf := captureLog(t)
	fc := newFakeCache()
	stk := newStack()
	inner := &countingService{Service: stk.svc}
	s := stk.cached(inner, fc)

	tests := []struct {
		name     string
		from, to time.Time
		wantMsg  string
	}{
		{"zero from", time.Time{}, day(10, 1), "from must be set"},
		{"zero to", day(10, 1), time.Time{}, "to must be set"},
		{"from after to", day(10, 2), day(10, 1), "from must not be after to"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := s.GetReportSummary(context.Background(), testUser, tt.from, tt.to)
			var ve *domain.ValidationError
			require.ErrorAs(t, err, &ve)
			assert.Equal(t, tt.wantMsg, ve.Message)
		})
	}
	gets, sets := fc.ops()
	assert.Zero(t, gets+sets)
	assert.Zero(t, inner.reportCalls)
	assert.NotContains(t, buf.String(), "cache miss")
}

type ctxKey struct{}

// ctxCache запоминает значение-маркер из ctx каждого обращения к кешу.
type ctxCache struct {
	*fakeCache
	mu    sync.Mutex
	marks []any
}

func (c *ctxCache) mark(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.marks = append(c.marks, ctx.Value(ctxKey{}))
}

func (c *ctxCache) GetJSON(ctx context.Context, key string, dst any) (bool, error) {
	c.mark(ctx)
	return c.fakeCache.GetJSON(ctx, key, dst)
}

func (c *ctxCache) SetJSON(ctx context.Context, key string, v any, ttl time.Duration) error {
	c.mark(ctx)
	return c.fakeCache.SetJSON(ctx, key, v, ttl)
}

// ctxService запоминает маркер из ctx, пришедшего в inner.
type ctxService struct {
	Service
	mark any
	err  error
}

func (c *ctxService) GetReportSummary(ctx context.Context, userID int64, from, to time.Time) (domain.ReportSummary, error) {
	c.mark = ctx.Value(ctxKey{})
	if c.err != nil {
		return domain.ReportSummary{}, c.err
	}
	return c.Service.GetReportSummary(ctx, userID, from, to)
}

func TestCachedPassesContextToCacheAndInner(t *testing.T) {
	captureLog(t)
	cc := &ctxCache{fakeCache: newFakeCache()}
	stk := seededStack(t)
	inner := &ctxService{Service: stk.svc}
	s := stk.cached(inner, cc)
	ctx := context.WithValue(context.Background(), ctxKey{}, "marker")

	_, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)

	assert.Equal(t, "marker", inner.mark)
	require.Len(t, cc.marks, 2, "GetJSON и SetJSON")
	assert.Equal(t, []any{"marker", "marker"}, cc.marks)
}

func TestCachedReportNotCachedOnCancel(t *testing.T) {
	captureLog(t)
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		fc := newFakeCache()
		stk := seededStack(t)
		inner := &ctxService{Service: stk.svc, err: cause}
		s := stk.cached(inner, fc)

		_, err := s.GetReportSummary(context.Background(), testUser, day(10, 1), day(10, 10))
		require.ErrorIs(t, err, cause)
		_, sets := fc.ops()
		assert.Equal(t, 0, sets, "отменённый отчёт не кешируется")
	}
}

func TestCachedHitSkipsInner(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	stk := seededStack(t)
	inner := &countingService{Service: stk.svc}
	s := stk.cached(inner, fc)
	ctx := context.Background()

	_, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	require.Equal(t, 1, inner.reportCalls)

	_, err = s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.Equal(t, 1, inner.reportCalls)
}

func TestCachedPassesThroughCSV(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	stk := newStack()
	s := stk.cached(stk.svc, fc)
	ctx := context.Background()

	summary, err := s.ImportTransactionsCSV(ctx, testUser, []byte("date,category,amount\n2026-10-01,еда,10\nbad,еда,1\n"), 2)
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Accepted)
	require.Len(t, summary.Errors, 1)
	assert.Equal(t, 3, summary.Errors[0].Index)

	got, err := s.ExportTransactionsCSV(ctx, testUser)
	require.NoError(t, err)
	assert.Equal(t, "id,date,category,amount,description\n1,2026-10-01,еда,10,\n", string(got))
	gets, sets := fc.ops()
	assert.Zero(t, gets+sets, "CSV не читает и не пишет кеш")
}

func TestCachedMetricsDefaultIsNop(t *testing.T) {
	captureLog(t)
	stk := seededStack(t)
	s := stk.cached(stk.svc, newFakeCache()) // без WithMetrics: no-op, паники нет
	_, err := s.GetReportSummary(context.Background(), testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.NotPanics(t, func() { WithMetrics(nil)(&cached{metrics: nopMetrics{}}) })
}

func TestCachedLogLinesAreStructured(t *testing.T) {
	buf := captureLog(t)
	fc := newFakeCache()
	fc.getErr = errors.New("redis down")
	stk := seededStack(t)
	s := stk.cached(stk.svc, fc)
	_, err := s.GetReportSummary(context.Background(), testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(buf.String(), "level=WARN msg=\"cache: read error, falling back to database\""))
}
