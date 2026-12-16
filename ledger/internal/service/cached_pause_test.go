package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/cache"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/redistest"
)

// pauseFixture - декоратор на сломанном кеше с управляемыми часами.
type pauseFixture struct {
	stk   stack
	fc    *fakeCache
	m     *fakeMetrics
	clock *fakeClock
	svc   Service
	log   *syncBuffer
}

func newPauseFixture(t *testing.T) pauseFixture {
	t.Helper()
	f := pauseFixture{stk: seededStack(t), fc: newFakeCache(), m: newFakeMetrics(), clock: newFakeClock(), log: captureLog(t)}
	f.svc = f.stk.cached(f.stk.svc, f.fc, WithMetrics(f.m), WithClock(f.clock.Now))
	return f
}

func (f pauseFixture) report(t *testing.T) {
	t.Helper()
	r, err := f.svc.GetReportSummary(context.Background(), testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.Equal(t, 180.30, r.Total)
}

func TestCachePauseAfterReadError(t *testing.T) {
	f := newPauseFixture(t)
	f.fc.getErrTo(errors.New("redis down"))

	f.report(t) // ошибка чтения открывает паузу
	gets, sets := f.fc.ops()
	assert.Equal(t, 1, gets)
	assert.Zero(t, sets)

	for range 3 { // пока пауза открыта, Redis не трогаем
		f.report(t)
	}
	gets, sets = f.fc.ops()
	assert.Equal(t, 1, gets, "во время паузы чтение не пробуется")
	assert.Zero(t, sets)
	assert.Equal(t, 1, f.m.read(CacheReport, ReadError))
	assert.Equal(t, 3, f.m.read(CacheReport, ReadBypass))
	assert.Equal(t, 4, f.m.write(CacheReport, WriteBypass), "запись не пробовали ни после ошибки, ни в паузу")
	assert.Equal(t, 1, strings.Count(f.log.String(), "cache disabled for a while"), "Warn при открытии паузы один раз")

	f.clock.Advance(cachePause - time.Millisecond)
	f.report(t)
	gets, _ = f.fc.ops()
	assert.Equal(t, 1, gets, "пауза ещё не истекла")

	f.clock.Advance(time.Millisecond)
	f.report(t)
	gets, _ = f.fc.ops()
	assert.Equal(t, 2, gets, "после паузы Redis пробуется снова")
	assert.Equal(t, 2, strings.Count(f.log.String(), "cache disabled for a while"), "новая ошибка - новая пауза")
}

func TestCacheResumesAfterPauseWhenRedisIsBack(t *testing.T) {
	f := newPauseFixture(t)
	f.fc.getErrTo(errors.New("redis down"))
	f.report(t)

	f.fc.getErrTo(nil)
	f.clock.Advance(cachePause)
	f.report(t) // промах и запись
	f.report(t) // попадание
	assert.Equal(t, 1, f.m.read(CacheReport, ReadHit))
	assert.Equal(t, 1, f.m.write(CacheReport, WriteOK))
}

func TestCachePauseAfterWriteError(t *testing.T) {
	f := newPauseFixture(t)
	f.fc.setErrTo(errors.New("redis readonly"))

	f.report(t) // чтение - промах, запись падает и открывает паузу
	assert.Equal(t, 1, f.m.write(CacheReport, WriteError))

	f.report(t)
	gets, sets := f.fc.ops()
	assert.Equal(t, 1, gets, "пауза после ошибки записи")
	assert.Equal(t, 1, sets)
	assert.Equal(t, 1, f.m.read(CacheReport, ReadBypass))
}

func TestCachePauseIsSharedByCacheKinds(t *testing.T) {
	// пауза общая для отчётов и бюджетов: это один Redis
	f := newPauseFixture(t)
	f.fc.getErrTo(errors.New("redis down"))
	f.report(t)
	_, err := f.svc.ListBudgets(context.Background(), testUser)
	require.NoError(t, err)
	gets, _ := f.fc.ops()
	assert.Equal(t, 1, gets)
	assert.Equal(t, 1, f.m.read(CacheBudgets, ReadBypass))
}

// Пока пауза открыта, ревизия из базы не читается: кеш всё равно не используется, а PostgreSQL и так несёт все чтения.
func TestCachePauseSkipsRevisionRead(t *testing.T) {
	stk := seededStack(t)
	fc := newFakeCache()
	m := newFakeMetrics()
	clock := newFakeClock()
	revs := &countingRevisions{RevisionRepository: stk.revs}
	svc := newCachedBudgets(stk.svc, fc, revs, WithMetrics(m), WithClock(clock.Now))
	fc.getErrTo(errors.New("redis down"))

	_, err := svc.GetReportSummary(context.Background(), testUser, day(10, 1), day(10, 10)) // открывает паузу
	require.NoError(t, err)
	require.Equal(t, 1, revs.gets)

	_, err = svc.GetReportSummary(context.Background(), testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	_, err = svc.ListBudgets(context.Background(), testUser)
	require.NoError(t, err)
	assert.Equal(t, 1, revs.gets, "в паузу ревизия не читается")
	assert.Equal(t, 1, m.read(CacheReport, ReadBypass))
	assert.Equal(t, 1, m.read(CacheBudgets, ReadBypass))
	assert.Equal(t, 1, m.write(CacheBudgets, WriteBypass))

	clock.Advance(cachePause)
	_, err = svc.GetReportSummary(context.Background(), testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.Equal(t, 2, revs.gets, "после паузы ревизия снова читается")
}

// countingRevisions считает чтения ревизии (тест вызывает декоратор последовательно).
type countingRevisions struct {
	domain.RevisionRepository
	gets int
}

func (r *countingRevisions) Get(ctx context.Context, userID int64) (int64, error) {
	r.gets++
	return r.RevisionRepository.Get(ctx, userID)
}

// Отмена контекста самим клиентом не означает, что Redis болен: пауза не открывается.
func TestCacheClientCancelDoesNotOpenPause(t *testing.T) {
	f := newPauseFixture(t)
	cc := &hangingGetCache{}
	svc := newCachedBudgets(f.stk.svc, cc, ctxFreeRevisions{f.stk.revs}, WithMetrics(f.m), WithClock(f.clock.Now))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	assert.Equal(t, 1, cc.gets)
	assert.Zero(t, f.m.read(CacheReport, ReadError), "отмена клиентом не ошибка Redis")
	assert.Equal(t, 1, f.m.read(CacheReport, ReadBypass), "отменённое чтение - bypass")

	_, err := svc.GetReportSummary(context.Background(), testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.Equal(t, 2, cc.gets, "кеш снова пробуется: пауза не открывалась")
	assert.Equal(t, 1, f.m.read(CacheReport, ReadBypass), "второй запрос не в паузе: bypass только от отменённого первого")
}

// Ошибка разбора значения - промах, а не сбой Redis: пауза не открывается.
func TestCacheDecodeErrorDoesNotOpenPause(t *testing.T) {
	f := newPauseFixture(t)
	key := reportKey(testUser, f.stk.rev(t, testUser), day(10, 1), day(10, 10))
	f.fc.data[key] = []byte("{not json")

	f.report(t)
	f.report(t)
	gets, _ := f.fc.ops()
	assert.Equal(t, 2, gets)
	assert.Zero(t, f.m.read(CacheReport, ReadBypass))
	assert.Equal(t, 1, f.m.read(CacheReport, ReadError))
	assert.Equal(t, 1, f.m.read(CacheReport, ReadHit), "значение перезаписано и прочитано")
}

func TestCacheMetricsCounters(t *testing.T) {
	f := newPauseFixture(t)
	ctx := context.Background()

	f.report(t) // miss + ok
	f.report(t) // hit
	_, err := f.svc.ListBudgets(ctx, testUser)
	require.NoError(t, err) // miss + ok

	assert.Equal(t, 1, f.m.read(CacheReport, ReadMiss))
	assert.Equal(t, 1, f.m.read(CacheReport, ReadHit))
	assert.Equal(t, 1, f.m.write(CacheReport, WriteOK))
	assert.Equal(t, 1, f.m.read(CacheBudgets, ReadMiss))
	assert.Equal(t, 1, f.m.write(CacheBudgets, WriteOK))
	assert.Zero(t, f.m.invalidations+f.m.revErrors)
}

// TestCachedRealRedisPausedServer: CLIENT PAUSE на настоящем Redis (LEDGER_TEST_REDIS_ADDR; без переменной тест пропускается).
// Декоратор отвечает из базы не дольше cacheOpTimeout, открывает паузу, и следующие запросы Redis не ждут.
func TestCachedRealRedisPausedServer(t *testing.T) {
	addr := redistest.Addr(t)
	captureLog(t)
	const db = redistest.DB
	c := cache.New(cache.Config{Addr: addr, DB: db})
	t.Cleanup(func() { _ = c.Close() })
	admin := redistest.Admin(t, addr)
	ctx := context.Background()
	require.NoError(t, c.Ping(ctx))
	require.NoError(t, admin.FlushDB(ctx).Err())
	t.Cleanup(func() { _ = admin.FlushDB(context.Background()).Err() }) // паузу тест дожидается сам (redistest.Pause)

	m := newFakeMetrics()
	stk := seededStack(t)
	inner := &countingService{Service: stk.svc}
	svc := stk.cached(inner, c, WithMetrics(m))

	// сначала всё работает: промах, запись, попадание
	_, err := svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	_, err = svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	require.Equal(t, 1, m.read(CacheReport, ReadHit))

	redistest.Pause(t, admin, 2500*time.Millisecond)

	// другой интервал: ключа нет, а Redis заморожен
	start := time.Now()
	r, err := svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	assert.Less(t, time.Since(start), cacheOpTimeout+500*time.Millisecond, "ответ из базы, а не ожидание Redis")
	assert.Positive(t, r.Total)
	assert.Equal(t, 1, m.read(CacheReport, ReadError))

	start = time.Now()
	_, err = svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	assert.Less(t, time.Since(start), cacheOpTimeout/2, "пауза после ошибки: Redis не трогаем")
	assert.Equal(t, 1, m.read(CacheReport, ReadBypass))
	assert.Equal(t, 3, inner.reportCalls, "первый интервал посчитан один раз, второй дважды: Redis недоступен")
}

// ctxFreeRevisions читает ревизию независимо от ctx: тест отмены доходит до кеша, а не останавливается на ревизии.
type ctxFreeRevisions struct{ domain.RevisionRepository }

func (r ctxFreeRevisions) Get(_ context.Context, userID int64) (int64, error) {
	return r.RevisionRepository.Get(context.Background(), userID)
}
