package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

// gateCache держит GET, пока тест не закроет release; entered сообщает о каждом начатом GET.
type gateCache struct {
	*fakeCache
	entered chan struct{}
	release chan struct{}
	gets    atomic.Int32
}

func newGateCache() *gateCache {
	return &gateCache{fakeCache: newFakeCache(), entered: make(chan struct{}, 100), release: make(chan struct{})}
}

func (c *gateCache) GetJSON(ctx context.Context, key string, dst any) (bool, error) {
	c.gets.Add(1)
	c.entered <- struct{}{}
	select {
	case <-c.release:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	return c.fakeCache.GetJSON(ctx, key, dst)
}

// halfOpenFixture - декоратор с паузой, которая только что истекла (следующий запрос становится пробой).
type halfOpenFixture struct {
	stk   stack
	m     *fakeMetrics
	clock *fakeClock
	svc   Service
	c     *cached
}

func newHalfOpenFixture(t *testing.T, cache Cache, revs domain.RevisionRepository) halfOpenFixture {
	t.Helper()
	captureLog(t)
	f := halfOpenFixture{stk: seededStack(t), m: newFakeMetrics(), clock: newFakeClock()}
	if revs == nil {
		revs = f.stk.revs
	}
	f.svc = NewCached(f.stk.svc, cache, revs, WithMetrics(f.m), WithClock(f.clock.Now))
	f.c = f.svc.(*cached)
	f.c.pausedUntil.Store(f.clock.Now().Add(cachePause).UnixNano()) // пауза открыта...
	f.clock.Advance(cachePause)                                     // ...и истекла
	return f
}

func (f halfOpenFixture) report(ctx context.Context) (domain.ReportSummary, error) {
	return f.svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
}

func (f halfOpenFixture) lastState() int {
	st := f.m.states()
	return st[len(st)-1]
}

// После паузы к Redis идёт ровно один GET (проба), остальные параллельные запросы работают как в паузе и ждут её вердикта.
func TestHalfOpenSingleProbe(t *testing.T) {
	gc := newGateCache()
	f := newHalfOpenFixture(t, gc, nil)

	const n = 20
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := f.report(context.Background())
			assert.NoError(t, err)
			assert.Equal(t, 180.30, r.Total)
		}()
	}
	select {
	case <-gc.entered: // проба дошла до Redis и висит
	case <-time.After(5 * time.Second):
		t.Fatal("проба не дошла до Redis")
	}
	require.Eventually(t, func() bool { return f.m.read(CacheReport, ReadBypass) == n-1 }, 5*time.Second, time.Millisecond,
		"остальные запросы проходят мимо висящей пробы")
	assert.Equal(t, int32(1), gc.gets.Load(), "во время пробы Redis трогает только она")
	assert.Equal(t, StateProbing, f.lastState())
	assert.Equal(t, 1, f.m.revisionReads(), "ревизию во время пробы читает только она")
	assert.Equal(t, n-1, f.m.write(CacheReport, WriteBypass))

	close(gc.release)
	wg.Wait()
	assert.Equal(t, int32(1), gc.gets.Load())
	assert.Equal(t, 1, f.m.probe(ProbeOK))
	assert.Equal(t, StateClosed, f.lastState())
	assert.Zero(t, f.c.pausedUntil.Load())
	assert.False(t, f.c.probing.Load(), "слот пробы свободен")
}

// Успешная проба (даже промах) закрывает паузу: следующие запросы работают с кешем.
func TestHalfOpenSuccessfulProbeClosesPause(t *testing.T) {
	f := newHalfOpenFixture(t, newFakeCache(), nil)
	for range 2 { // проба: промах и запись; затем попадание
		_, err := f.report(context.Background())
		require.NoError(t, err)
	}
	assert.Equal(t, 1, f.m.probe(ProbeOK))
	assert.Equal(t, 1, f.m.read(CacheReport, ReadHit))
	assert.Equal(t, 1, f.m.write(CacheReport, WriteOK))
	assert.Equal(t, []int{StateProbing, StateClosed}, f.m.states())
}

// Неудачная проба открывает паузу заново: запросы идут в обход, пока она не истечёт, затем новая проба.
func TestHalfOpenFailedProbeReopensPause(t *testing.T) {
	fc := newFakeCache()
	fc.getErrTo(errors.New("redis still down"))
	f := newHalfOpenFixture(t, fc, nil)

	_, err := f.report(context.Background()) // проба падает
	require.NoError(t, err)
	gets, _ := fc.ops()
	assert.Equal(t, 1, gets)
	assert.Equal(t, 1, f.m.probe(ProbeError))
	assert.Equal(t, f.clock.Now().Add(cachePause).UnixNano(), f.c.pausedUntil.Load(), "пауза началась заново")
	assert.False(t, f.c.probing.Load())
	assert.Equal(t, []int{StateProbing, StateOpen}, f.m.states())

	_, err = f.report(context.Background())
	require.NoError(t, err)
	gets, _ = fc.ops()
	assert.Equal(t, 1, gets, "снова пауза")
	assert.Equal(t, 1, f.m.read(CacheReport, ReadBypass))

	fc.getErrTo(nil)
	f.clock.Advance(cachePause)
	_, err = f.report(context.Background()) // новая проба проходит
	require.NoError(t, err)
	assert.Equal(t, 1, f.m.probe(ProbeOK))
	assert.Zero(t, f.c.pausedUntil.Load())
}

// Проба, прерванная отменой клиента, слот освобождает и паузу не продлевает: следующий запрос становится пробой.
func TestHalfOpenAbortedProbeFreesSlot(t *testing.T) {
	cc := &hangingGetCache{}
	stk := seededStack(t)
	f := newHalfOpenFixture(t, cc, ctxFreeRevisions{stk.revs})
	until := f.c.pausedUntil.Load()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = f.report(ctx)
	assert.Equal(t, 1, cc.gets)
	assert.Equal(t, 1, f.m.probe(ProbeAborted))
	assert.False(t, f.c.probing.Load(), "слот пробы свободен")
	assert.Equal(t, until, f.c.pausedUntil.Load(), "пауза не продлевалась")
	assert.Equal(t, StateOpen, f.lastState())

	_, err := f.report(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, cc.gets, "следующий запрос стал пробой")
}

// Проба без обращения к Redis (ревизию прочитать не удалось) тоже освобождает слот и паузу не меняет.
func TestHalfOpenProbeWithoutVerdictFreesSlot(t *testing.T) {
	fc := newFakeCache()
	stk := seededStack(t)
	f := newHalfOpenFixture(t, fc, getFailingRevisions{stk.revs})
	until := f.c.pausedUntil.Load()

	_, err := f.report(context.Background())
	require.NoError(t, err, "ответ из базы")
	gets, _ := fc.ops()
	assert.Zero(t, gets)
	assert.Equal(t, 1, f.m.probe(ProbeAborted))
	assert.False(t, f.c.probing.Load())
	assert.Equal(t, until, f.c.pausedUntil.Load())
}

type getFailingRevisions struct{ domain.RevisionRepository }

func (getFailingRevisions) Get(context.Context, int64) (int64, error) {
	return 0, errors.New("pg down")
}

// Гистограммы замеряют только выполненные операции: GET и SET при промахе, ревизию и расчёт из базы; в паузе - только расчёт.
func TestCacheDurationsRecorded(t *testing.T) {
	f := newPauseFixture(t)
	f.report(t) // ревизия, GET (промах), расчёт, SET
	assert.Equal(t, 1, f.m.op(CacheReport, OpGet))
	assert.Equal(t, 1, f.m.op(CacheReport, OpSet))
	assert.Equal(t, 1, f.m.revReads)
	assert.Equal(t, 1, f.m.sources[CacheReport])

	f.report(t) // ревизия и GET (попадание): расчёта нет
	assert.Equal(t, 2, f.m.op(CacheReport, OpGet))
	assert.Equal(t, 1, f.m.op(CacheReport, OpSet))
	assert.Equal(t, 2, f.m.revReads)
	assert.Equal(t, 1, f.m.sources[CacheReport])

	f.fc.getErrTo(errors.New("redis down"))
	f.report(t) // ошибка GET тоже замеряется
	assert.Equal(t, 3, f.m.op(CacheReport, OpGet))
	f.report(t) // пауза: ни ревизии, ни Redis; расчёт из базы
	assert.Equal(t, 3, f.m.op(CacheReport, OpGet))
	assert.Equal(t, 3, f.m.revReads)
	assert.Equal(t, 3, f.m.sources[CacheReport])
}

// Неудачная проба пишет ровно один Warn (о паузе), а не два.
func TestHalfOpenFailedProbeSingleWarn(t *testing.T) {
	fc := newFakeCache()
	fc.getErrTo(errors.New("redis still down"))
	f := newHalfOpenFixture(t, fc, nil)
	buf := captureLog(t)

	_, err := f.report(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(buf.String(), "level=WARN"), buf.String())
}

// Проба с промахом и ошибкой SET открывает паузу: слот пробы ещё занят, но вердикт уже вынесен.
func TestHalfOpenProbeSetErrorOpensPause(t *testing.T) {
	fc := newFakeCache()
	fc.setErrTo(errors.New("redis set failed"))
	f := newHalfOpenFixture(t, fc, nil)

	_, err := f.report(context.Background())
	require.NoError(t, err)
	assert.Equal(t, f.clock.Now().Add(cachePause).UnixNano(), f.c.pausedUntil.Load())
	assert.Equal(t, StateOpen, f.lastState())

	gets, _ := fc.ops()
	_, err = f.report(context.Background())
	require.NoError(t, err)
	gets2, _ := fc.ops()
	assert.Equal(t, gets, gets2, "следующий запрос идёт в обход без GET")
}

// setGateCache держит SET, пока тест не закроет release.
type setGateCache struct {
	*fakeCache
	entered chan struct{}
	release chan struct{}
}

func (c *setGateCache) SetJSON(ctx context.Context, key string, v any, ttl time.Duration) error {
	c.entered <- struct{}{}
	<-c.release
	return c.fakeCache.SetJSON(ctx, key, v, ttl)
}

// Пока проба после вердикта ok висит на SET, ошибка GET у параллельного closed-запроса открывает паузу.
func TestHalfOpenParallelErrorDuringProbeTail(t *testing.T) {
	sc := &setGateCache{fakeCache: newFakeCache(), entered: make(chan struct{}, 10), release: make(chan struct{})}
	f := newHalfOpenFixture(t, sc, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.report(context.Background())
	}()
	select {
	case <-sc.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("проба не дошла до SET")
	}
	require.Zero(t, f.c.pausedUntil.Load(), "вердикт ok вынесен")
	require.True(t, f.c.probing.Load(), "слот пробы ещё занят")

	sc.getErrTo(errors.New("redis down"))
	_, err := f.report(context.Background()) // closed-запрос: GET падает
	require.NoError(t, err)
	assert.NotZero(t, f.c.pausedUntil.Load(), "пауза открылась, несмотря на идущий хвост пробы")
	assert.Equal(t, StateOpen, f.lastState())

	close(sc.release)
	<-done
}
