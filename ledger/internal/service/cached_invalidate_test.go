package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/cache"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/memory"
)

// stubService возвращает заданные сводку и ошибку из импорта, остальное берёт у Service.
type stubService struct {
	Service
	summary domain.ImportSummary
	err     error
}

func (s stubService) ImportTransactions(context.Context, int64, []domain.Transaction, int) (domain.ImportSummary, error) {
	return s.summary, s.err
}

func (s stubService) ImportTransactionsCSV(context.Context, int64, []byte, int) (domain.ImportSummary, error) {
	return s.summary, s.err
}

func ignoreErr(err error) error {
	if err == nil {
		return errors.New("ожидалась ошибка")
	}
	return nil
}

// TestCachedWriteMovesRevision: успешная запись поднимает ревизию (следующее чтение идёт по новому ключу),
// отклонённая - нет, и ни та ни другая не обращаются к Redis.
func TestCachedWriteMovesRevision(t *testing.T) {
	okTx := domain.Transaction{Amount: 5, Category: "food", Date: day(10, 1)}
	tests := []struct {
		name   string
		budget *domain.Budget // бюджет до операции
		op     func(ctx context.Context, s Service) error
		bumped bool // операция поднимает ревизию
	}{
		{name: "add transaction", op: func(ctx context.Context, s Service) error {
			_, err := s.AddTransaction(ctx, testUser, okTx)
			return err
		}, bumped: true},
		{name: "add invalid transaction", op: func(ctx context.Context, s Service) error {
			_, err := s.AddTransaction(ctx, testUser, domain.Transaction{Amount: -1, Category: "food", Date: day(10, 1)})
			return ignoreErr(err)
		}},
		{name: "add over budget", budget: &domain.Budget{Category: "food", Limit: 1}, op: func(ctx context.Context, s Service) error {
			_, err := s.AddTransaction(ctx, testUser, okTx)
			if !errors.Is(err, domain.ErrBudgetExceeded) {
				return fmt.Errorf("want budget exceeded, got %v", err)
			}
			return nil
		}},
		{name: "import with accepted", op: func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactions(ctx, testUser, []domain.Transaction{okTx, {Amount: -1}}, 2)
			return err
		}, bumped: true},
		{name: "import all rejected", op: func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactions(ctx, testUser, []domain.Transaction{{Amount: -1}}, 2)
			return err
		}},
		{name: "import empty", op: func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactions(ctx, testUser, nil, 2)
			return err
		}},
		{name: "csv import with accepted", op: func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactionsCSV(ctx, testUser, []byte("date,category,amount\n2026-10-01,food,1\nbad,food,1\n"), 2)
			return err
		}, bumped: true},
		{name: "csv import all rejected", op: func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactionsCSV(ctx, testUser, []byte("date,category,amount\nbad,food,1\n"), 2)
			return err
		}},
		{name: "set budget", op: func(ctx context.Context, s Service) error {
			return s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 10})
		}, bumped: true},
		{name: "set invalid budget", op: func(ctx context.Context, s Service) error {
			return ignoreErr(s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 0}))
		}},
		{name: "list transactions", op: func(ctx context.Context, s Service) error {
			_, err := s.ListTransactions(ctx, testUser)
			return err
		}},
		{name: "export csv", op: func(ctx context.Context, s Service) error {
			_, err := s.ExportTransactionsCSV(ctx, testUser)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			captureLog(t)
			ctx := context.Background()
			stk := newStack()
			if tt.budget != nil {
				require.NoError(t, stk.svc.SetBudget(ctx, testUser, *tt.budget))
			}
			fc := newFakeCache()
			inner := &countingService{Service: stk.svc}
			s := stk.cached(inner, fc)
			// отчёт за интервал уже в кеше
			_, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
			require.NoError(t, err)
			before := stk.rev(t, testUser)
			oldKey := reportKey(testUser, before, day(10, 1), day(10, 31))
			require.True(t, fc.has(oldKey))
			_, setsBefore := fc.ops()

			require.NoError(t, tt.op(ctx, s))

			_, setsAfter := fc.ops()
			assert.Equal(t, setsBefore, setsAfter, "запись Redis не трогает")
			assert.True(t, fc.has(oldKey), "ключи не удаляются: их закрывает новая ревизия")
			calls := inner.reportCalls
			_, err = s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
			require.NoError(t, err)
			if tt.bumped {
				assert.Greater(t, stk.rev(t, testUser), before)
				assert.Equal(t, calls+1, inner.reportCalls, "после записи отчёт пересчитан")
			} else {
				assert.Equal(t, before, stk.rev(t, testUser))
				assert.Equal(t, calls, inner.reportCalls, "отчёт остался в кеше")
			}
		})
	}
}

func TestCachedWriteDoesNotTouchRedis(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	stk := newStack()
	s := stk.cached(stk.svc, fc)
	ctx := context.Background()

	require.NoError(t, s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))
	_, err := s.AddTransaction(ctx, testUser, domain.Transaction{Amount: 1, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)
	_, err = s.ImportTransactions(ctx, testUser, []domain.Transaction{{Amount: 1, Category: "food", Date: day(10, 1)}}, 1)
	require.NoError(t, err)
	_, err = s.ImportTransactionsCSV(ctx, testUser, []byte("date,category,amount\n2026-10-01,food,1\n"), 1)
	require.NoError(t, err)

	gets, sets := fc.ops()
	assert.Zero(t, gets+sets, "запись не ходит в Redis: ни чтения, ни записи, ни удаления")
	assert.EqualValues(t, 4, stk.rev(t, testUser))
}

func TestCachedReportRecalculatedAfterWrite(t *testing.T) {
	buf := captureLog(t)
	fc := newFakeCache()
	stk := newStack()
	s := stk.cached(stk.svc, fc)
	ctx := context.Background()

	_, err := s.AddTransaction(ctx, testUser, domain.Transaction{Amount: 10, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)
	first, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	require.Equal(t, 10.0, first.Total)

	_, err = s.AddTransaction(ctx, testUser, domain.Transaction{Amount: 5, Category: "food", Date: day(10, 2)})
	require.NoError(t, err)
	second, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	assert.Equal(t, 15.0, second.Total, "после записи отчёт пересчитан, а не взят из кеша")

	require.NoError(t, s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 30}))
	third, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	require.NotNil(t, third.Categories[0].PercentOfBudget)
	assert.Equal(t, 50.0, *third.Categories[0].PercentOfBudget)
	assert.Equal(t, 3, strings.Count(buf.String(), `msg="cache miss"`))
}

// lateSetService считает отчёт у inner и только после этого вызывает hook: так читатель, уже прочитавший ревизию,
// успевает записать результат в кеш после чужой записи.
type lateSetService struct {
	Service
	hook func()
}

func (l lateSetService) GetReportSummary(ctx context.Context, userID int64, from, to time.Time) (domain.ReportSummary, error) {
	r, err := l.Service.GetReportSummary(ctx, userID, from, to)
	if l.hook != nil {
		l.hook()
	}
	return r, err
}

// TestCachedLateSetDoesNotServeStale - гонка из ревью: читатель прочитал ревизию N, посчитал отчёт, запись подняла
// ревизию до N+1, читатель записал старый отчёт в кеш. Старый отчёт лежит под ключом rN, а следующий читатель
// смотрит ключ r(N+1) и получает свежие данные.
func TestCachedLateSetDoesNotServeStale(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	stk := newStack()
	ctx := context.Background()
	_, err := stk.svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 10, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)

	late := lateSetService{Service: stk.svc}
	late.hook = func() {
		// запись приходит после расчёта отчёта, но до SET читателя
		_, err := stk.svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 5, Category: "food", Date: day(10, 2)})
		require.NoError(t, err)
	}
	s := stk.cached(late, fc)

	stale, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	assert.Equal(t, 10.0, stale.Total, "читатель вернул то, что видел до записи")
	assert.True(t, fc.has(reportKey(testUser, 1, day(10, 1), day(10, 31))), "старый отчёт записан под старой ревизией")

	late.hook = nil
	s = stk.cached(late, fc)
	fresh, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	assert.Equal(t, 15.0, fresh.Total, "следующий читатель не видит запоздавший SET")
}

// TestCachedTwoReplicas: две реплики (два декоратора на общем Redis и общем хранилище). Запись через одну сразу видна
// при чтении через другую, без обмена сообщениями между ними. Обе реплики до записи успели закешировать отчёт и бюджеты.
func TestCachedTwoReplicas(t *testing.T) {
	captureLog(t)
	mr := miniredis.RunT(t)
	c := cache.New(cache.Config{Addr: mr.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	stk := newStack()
	ma, mb := newFakeMetrics(), newFakeMetrics()
	a := stk.cached(stk.svc, c, WithMetrics(ma))
	b := stk.cached(stk.svc, c, WithMetrics(mb))
	ctx := context.Background()

	_, err := a.AddTransaction(ctx, testUser, domain.Transaction{Amount: 10, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)
	require.NoError(t, a.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 50}))
	r, err := a.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	require.Equal(t, 10.0, r.Total)
	budgets, err := a.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	require.Equal(t, 50.0, budgets[0].Limit)

	r, err = b.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	require.Equal(t, 10.0, r.Total)
	assert.Equal(t, 1, mb.read(CacheReport, ReadHit), "B читает отчёт из общего кеша, а не считает сам")
	budgets, err = b.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	require.Equal(t, 50.0, budgets[0].Limit)
	assert.Equal(t, 1, mb.read(CacheBudgets, ReadHit), "B читает бюджеты из общего кеша")

	_, err = b.AddTransaction(ctx, testUser, domain.Transaction{Amount: 5, Category: "food", Date: day(10, 2)})
	require.NoError(t, err)
	r, err = a.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	assert.Equal(t, 15.0, r.Total, "запись через B сразу видна на A")

	require.NoError(t, b.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))
	budgets, err = a.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	require.Len(t, budgets, 1)
	assert.Equal(t, 100.0, budgets[0].Limit, "новый лимит, записанный через B, виден на A, хотя A закешировала старый")
	assert.Equal(t, 2, ma.read(CacheBudgets, ReadMiss), "после записи A снова пошла в базу")
}

// lateBudgetsService считает список бюджетов у inner и только после этого вызывает hook (аналог lateSetService).
type lateBudgetsService struct {
	Service
	hook func()
}

func (l lateBudgetsService) ListBudgets(ctx context.Context, userID int64) ([]domain.Budget, error) {
	r, err := l.Service.ListBudgets(ctx, userID)
	if l.hook != nil {
		l.hook()
	}
	return r, err
}

// TestCachedLateBudgetsSetDoesNotServeStale - та же гонка для кеша бюджетов: читатель прочитал ревизию N и посчитал
// список, SetBudget поднял ревизию, читатель записал старый список. Он лежит под ключом rN, а следующий читатель
// смотрит ключ r(N+1) и видит новый лимит.
func TestCachedLateBudgetsSetDoesNotServeStale(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	stk := newStack()
	ctx := context.Background()
	require.NoError(t, stk.svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 10}))
	oldRev := stk.rev(t, testUser)

	late := lateBudgetsService{Service: stk.svc}
	late.hook = func() {
		require.NoError(t, stk.svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 20}))
	}
	s := stk.cached(late, fc)

	stale, err := s.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	require.Len(t, stale, 1)
	assert.Equal(t, 10.0, stale[0].Limit, "читатель вернул то, что видел до записи")
	assert.True(t, fc.has(budgetsKey(testUser, oldRev)), "старый список записан под старой ревизией")
	assert.False(t, fc.has(budgetsKey(testUser, oldRev+1)))

	late.hook = nil
	s = stk.cached(late, fc)
	fresh, err := s.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	require.Len(t, fresh, 1)
	assert.Equal(t, 20.0, fresh[0].Limit, "следующий читатель не видит запоздавший SET")
	assert.True(t, fc.has(budgetsKey(testUser, oldRev+1)))
}

func TestCachedRevisionReadErrorServesFromInner(t *testing.T) {
	buf := captureLog(t)
	fc := newFakeCache()
	m := newFakeMetrics()
	stk := seededStack(t)
	inner := &countingService{Service: stk.svc}
	s := newCachedBudgets(inner, fc, failingGetRevisions{RevisionRepository: stk.revs, err: errors.New("pg down")}, WithMetrics(m))
	ctx := context.Background()

	report, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.Equal(t, 180.30, report.Total)
	_, err = s.ListBudgets(ctx, testUser)
	require.NoError(t, err)

	assert.Equal(t, 1, inner.reportCalls)
	assert.Equal(t, 1, inner.budgetCalls)
	gets, sets := fc.ops()
	assert.Zero(t, gets+sets, "без ревизии кеш не трогается")
	assert.Equal(t, 2, m.revErrors)
	assert.Contains(t, buf.String(), "pg down")
	assert.Contains(t, buf.String(), "level=WARN")
}

func TestCachedRevisionReadCanceledIsNotCountedAsError(t *testing.T) {
	captureLog(t)
	m := newFakeMetrics()
	stk := seededStack(t)
	s := newCachedBudgets(stk.svc, newFakeCache(), failingGetRevisions{RevisionRepository: stk.revs, err: context.Canceled}, WithMetrics(m))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	assert.Zero(t, m.revErrors, "отмена клиентом - не сбой хранилища")
}

// TestCachedBumpFailureIsCountedAndReturned: если запись не смогла поднять ревизию, клиент получает ошибку,
// а счётчик ошибок инвалидации растёт. Откат данных при ошибке Bump проверяет TestBumpFailureRollsBackWrite на PostgreSQL
// (память откатов не знает).
func TestCachedBumpFailureIsCountedAndReturned(t *testing.T) {
	captureLog(t)
	boom := errors.New("boom")
	st := memory.New()
	svc := New(st.Repos(), failingTx{st: st, err: boom}) // Revisions вне транзакции рабочий, падает только Bump внутри неё
	m := newFakeMetrics()
	fc := newFakeCache()
	s := newCachedBudgets(svc, fc, st.Repos().Revisions, WithMetrics(m))
	ctx := context.Background()

	err := s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100})
	require.ErrorIs(t, err, ErrRevisionBump)
	assert.Equal(t, 1, m.invalidations)

	_, err = s.AddTransaction(ctx, testUser, domain.Transaction{Amount: 1, Category: "food", Date: day(10, 1)})
	require.ErrorIs(t, err, ErrRevisionBump)
	assert.Equal(t, 2, m.invalidations)

	summary, err := s.ImportTransactions(ctx, testUser, []domain.Transaction{
		{Amount: 1, Category: "food", Date: day(10, 1)}, {Amount: 2, Category: "food", Date: day(10, 2)},
	}, 1)
	require.NoError(t, err)
	assert.Equal(t, 2, summary.Rejected, "строки с ошибкой Bump отклонены")
	assert.Equal(t, 4, m.invalidations, "каждая отклонённая строка импорта считается")

	// отклонённая валидацией запись - не ошибка инвалидации
	require.Error(t, s.SetBudget(ctx, testUser, domain.Budget{Category: "", Limit: 1}))
	assert.Equal(t, 4, m.invalidations)
}

// cancelBumpTx отменяет контекст запроса внутри Bump и возвращает ошибку, не похожую на отмену: так бывает, когда драйвер
// оборачивает причину в свою ошибку или клиент уходит, пока запись ждёт строку ревизии.
type cancelBumpTx struct {
	st     *memory.Store
	cancel context.CancelFunc
	err    error
}

type cancelRevisions struct {
	domain.RevisionRepository
	cancel context.CancelFunc
	err    error
}

func (c cancelRevisions) Bump(context.Context, int64) error {
	c.cancel()
	return c.err
}

func (f cancelBumpTx) WithinTx(ctx context.Context, fn func(context.Context, domain.Repos) error) error {
	return f.st.WithinTx(ctx, func(ctx context.Context, r domain.Repos) error {
		r.Revisions = cancelRevisions{RevisionRepository: r.Revisions, cancel: f.cancel, err: f.err}
		return fn(ctx, r)
	})
}

// TestCachedBumpCanceledByClientIsNotInvalidationError: дедлайн или отмена клиента, пришедшие во время Bump, - не сбой
// хранилища. Ошибка возвращается клиенту, но счётчик ошибок инвалидации (на него ставят алерт) не растёт и Warn не пишется.
func TestCachedBumpCanceledByClientIsNotInvalidationError(t *testing.T) {
	boom := errors.New("write tcp: i/o timeout")
	tests := []struct {
		name string
		run  func(t *testing.T, st *memory.Store) (Service, context.Context, *fakeMetrics)
	}{
		{"ctx canceled during Bump", func(t *testing.T, st *memory.Store) (Service, context.Context, *fakeMetrics) {
			ctx, cancel := context.WithCancel(context.Background())
			m := newFakeMetrics()
			svc := New(st.Repos(), cancelBumpTx{st: st, cancel: cancel, err: boom})
			return newCachedBudgets(svc, newFakeCache(), st.Repos().Revisions, WithMetrics(m)), ctx, m
		}},
		{"deadline exceeded in error chain", func(t *testing.T, st *memory.Store) (Service, context.Context, *fakeMetrics) {
			m := newFakeMetrics()
			svc := New(st.Repos(), failingTx{st: st, err: fmt.Errorf("wait for row lock: %w", context.DeadlineExceeded)})
			return newCachedBudgets(svc, newFakeCache(), st.Repos().Revisions, WithMetrics(m)), context.Background(), m
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := captureLog(t)
			s, ctx, m := tt.run(t, memory.New())

			err := s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100})
			require.ErrorIs(t, err, ErrRevisionBump, "клиент получает ошибку")
			_, err = s.AddTransaction(ctx, testUser, domain.Transaction{Amount: 1, Category: "food", Date: day(10, 1)})
			require.Error(t, err)

			assert.Zero(t, m.invalidations, "отмена клиента не загрязняет метрику")
			assert.NotContains(t, buf.String(), "revision bump failed")
		})
	}
}

// TestCachedClientCancelIsNotCacheError: отмена запроса клиентом после расчёта отчёта не считается ошибкой Redis:
// SET с отменённым ctx не пробуется (bypass), ошибок записи и паузы нет.
func TestCachedClientCancelIsNotCacheError(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	m := newFakeMetrics()
	stk := seededStack(t)
	ctx, cancel := context.WithCancel(context.Background())
	late := lateSetService{Service: stk.svc, hook: cancel} // клиент уходит после расчёта, до SET
	s := stk.cached(late, fc, WithMetrics(m))

	_, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)

	_, sets := fc.ops()
	assert.Zero(t, sets, "SET отменённым запросом не пробуется")
	assert.Equal(t, 1, m.write(CacheReport, WriteBypass))
	assert.Zero(t, m.write(CacheReport, WriteError))
	assert.Zero(t, m.read(CacheReport, ReadError))
	assert.Zero(t, s.(*cached).pausedUntil.Load(), "пауза не открывалась")
}

// TestCachedInterruptedImportRevisionMatchesAccepted: импорт, прерванный отменой после K принятых строк, поднял ревизию
// ровно на K, кеш прежнего отчёта закрыт новым ключом, и следующий отчёт свежий. Сервис настоящий (память), а не заглушка.
func TestCachedInterruptedImportRevisionMatchesAccepted(t *testing.T) {
	captureLog(t)
	st := memory.New()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New(st.Repos(), &cancelAfterAddsTx{st: st, after: 2, cancel: cancel})
	fc := newFakeCache()
	m := newFakeMetrics()
	s := newCachedBudgets(svc, fc, st.Repos().Revisions, WithMetrics(m))
	bg := context.Background()

	before, err := s.GetReportSummary(bg, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	require.Zero(t, before.Total)
	require.Equal(t, 1, m.write(CacheReport, WriteOK), "пустой отчёт закеширован")

	summary, err := s.ImportTransactions(ctx, testUser, importTxs(6, "food", 10), 1)
	require.ErrorIs(t, err, context.Canceled)
	require.Positive(t, summary.Accepted)
	require.Less(t, summary.Accepted, 6, "импорт прерван")

	rev, err := st.Repos().Revisions.Get(bg, testUser)
	require.NoError(t, err)
	assert.EqualValues(t, summary.Accepted, rev, "ревизия выросла на число принятых, ни одна запись не осталась без ревизии")
	expenses, err := st.Repos().Expenses.List(bg, testUser)
	require.NoError(t, err)
	assert.Len(t, expenses, summary.Accepted)
	assert.Zero(t, m.invalidations)

	after, err := s.GetReportSummary(bg, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	assert.Equal(t, 2, m.read(CacheReport, ReadMiss), "после импорта отчёт - промах, ключ новой ревизии")
	assert.Equal(t, 10*float64(summary.Accepted), after.Total, "в отчёте все принятые строки")
}

// cancelAfterAddsTx отменяет ctx после after-го успешного Expenses.Add (до Bump): так отмена приходит между записью и ревизией.
type cancelAfterAddsTx struct {
	st     *memory.Store
	after  int
	cancel context.CancelFunc
	mu     sync.Mutex
	n      int
}

func (c *cancelAfterAddsTx) WithinTx(ctx context.Context, fn func(context.Context, domain.Repos) error) error {
	return c.st.WithinTx(ctx, func(ctx context.Context, r domain.Repos) error {
		r.Expenses = &cancelAfterAddsExpenses{ExpenseRepository: r.Expenses, tx: c}
		return fn(ctx, r)
	})
}

type cancelAfterAddsExpenses struct {
	domain.ExpenseRepository
	tx *cancelAfterAddsTx
}

func (e *cancelAfterAddsExpenses) Add(ctx context.Context, userID int64, t domain.Transaction) (domain.Transaction, error) {
	saved, err := e.ExpenseRepository.Add(ctx, userID, t)
	if err == nil {
		e.tx.mu.Lock()
		e.tx.n++
		if e.tx.n == e.tx.after {
			e.tx.cancel()
		}
		e.tx.mu.Unlock()
	}
	return saved, err
}

func TestCachedInterruptedImportKeepsSummary(t *testing.T) {
	for _, csv := range []bool{false, true} {
		t.Run(fmt.Sprintf("csv=%v", csv), func(t *testing.T) {
			captureLog(t)
			fc := newFakeCache()
			cause := fmt.Errorf("import interrupted: %w", context.Canceled)
			stk := newStack()
			inner := stubService{Service: stk.svc, summary: domain.ImportSummary{Accepted: 2, Errors: []domain.ImportError{}}, err: cause}
			s := stk.cached(inner, fc)

			var summary domain.ImportSummary
			var err error
			if csv {
				summary, err = s.ImportTransactionsCSV(context.Background(), testUser, []byte("x"), 1)
			} else {
				summary, err = s.ImportTransactions(context.Background(), testUser, nil, 1)
			}
			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, 2, summary.Accepted, "частичная сводка проходит как есть")
			gets, sets := fc.ops()
			assert.Zero(t, gets+sets)
		})
	}
}

// hangingGetCache зависает на чтении и записи до отмены ctx и считает обращения.
type hangingGetCache struct {
	Cache
	gets, sets int
}

func (c *hangingGetCache) GetJSON(ctx context.Context, _ string, _ any) (bool, error) {
	c.gets++
	<-ctx.Done()
	return false, ctx.Err()
}

func (c *hangingGetCache) SetJSON(ctx context.Context, _ string, _ any, _ time.Duration) error {
	c.sets++
	<-ctx.Done()
	return ctx.Err()
}

// TestCachedReportFastWhenCacheHangs: зависший Redis задерживает отчёт не дольше cacheOpTimeout, запись в него не пробуется,
// а после первой ошибки открыта пауза: следующие запросы вообще не ждут Redis.
func TestCachedReportFastWhenCacheHangs(t *testing.T) {
	captureLog(t)
	hc := &hangingGetCache{}
	m := newFakeMetrics()
	sp := newSpy()
	s := newCachedBudgets(sp.service(), hc, sp.store.Repos().Revisions, WithMetrics(m))
	ctx := context.Background()

	start := time.Now()
	_, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.Less(t, time.Since(start), cacheOpTimeout+500*time.Millisecond)
	assert.Equal(t, 1, hc.gets)
	assert.Zero(t, hc.sets, "после неудачного чтения запись в кеш не пробуется")

	start = time.Now()
	_, err = s.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	assert.Less(t, time.Since(start), cacheOpTimeout/2, "пауза: Redis не ждём")
	assert.Equal(t, 1, hc.gets)
	assert.Zero(t, hc.sets)
	assert.Equal(t, 1, m.read(CacheBudgets, ReadBypass))
}

// Настоящий кеш на закрытом miniredis (без БД): запись и отчёт проходят успешно и быстро, а не ждут Redis.
func TestCachedWithDeadRedisIsFast(t *testing.T) {
	captureLog(t)
	mr := miniredis.RunT(t)
	c := cache.New(cache.Config{Addr: mr.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	mr.Close()
	sp := newSpy()
	svc := newCachedBudgets(sp.service(), c, sp.store.Repos().Revisions)
	ctx := context.Background()

	start := time.Now()
	_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 5, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)
	_, err = svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 2*time.Second)
}

// Испорченное значение в кеше - промах: результат берётся из базы и перезаписывает ключ, пауза не открывается.
func TestCachedCorruptValueIsOverwritten(t *testing.T) {
	captureLog(t)
	mr := miniredis.RunT(t)
	c := cache.New(cache.Config{Addr: mr.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	m := newFakeMetrics()
	sp := newSpy()
	svc := newCachedBudgets(sp.service(), c, sp.store.Repos().Revisions, WithMetrics(m))
	ctx := context.Background()
	from, to := day(10, 1), day(10, 31)
	key := reportKey(testUser, 0, from, to)

	require.NoError(t, mr.Set(key, "{not json"))
	_, err := svc.GetReportSummary(ctx, testUser, from, to)
	require.NoError(t, err)

	var got domain.ReportSummary
	ok, err := c.GetJSON(ctx, key, &got)
	require.NoError(t, err, "ключ должен быть перезаписан корректным JSON")
	assert.True(t, ok)
	assert.Equal(t, 1, m.read(CacheReport, ReadError), "ошибка разбора считается ошибкой чтения")
	assert.Equal(t, 1, m.write(CacheReport, WriteOK), "кеш жив: ключ перезаписан")
}
