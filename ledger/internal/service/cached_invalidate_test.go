package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/cache"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

const reportPrefix = "report:summary:1:"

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

func TestCachedInvalidatesReports(t *testing.T) {
	okTx := domain.Transaction{Amount: 5, Category: "food", Date: day(10, 1)}
	tests := []struct {
		name           string
		budget         *domain.Budget // бюджет до операции
		op             func(ctx context.Context, s Service) error
		wantInvalidate bool
	}{
		{"add transaction", nil, func(ctx context.Context, s Service) error {
			_, err := s.AddTransaction(ctx, testUser, okTx)
			return err
		}, true},
		{"add invalid transaction", nil, func(ctx context.Context, s Service) error {
			_, err := s.AddTransaction(ctx, testUser, domain.Transaction{Amount: -1, Category: "food", Date: day(10, 1)})
			return ignoreErr(err)
		}, false},
		{"add over budget", &domain.Budget{Category: "food", Limit: 1}, func(ctx context.Context, s Service) error {
			_, err := s.AddTransaction(ctx, testUser, okTx)
			if !errors.Is(err, domain.ErrBudgetExceeded) {
				return fmt.Errorf("want budget exceeded, got %v", err)
			}
			return nil
		}, false},
		{"import with accepted", nil, func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactions(ctx, testUser, []domain.Transaction{okTx, {Amount: -1}}, 2)
			return err
		}, true},
		{"import all rejected", nil, func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactions(ctx, testUser, []domain.Transaction{{Amount: -1}}, 2)
			return err
		}, false},
		{"import empty", nil, func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactions(ctx, testUser, nil, 2)
			return err
		}, false},
		{"import bad workers", nil, func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactions(ctx, testUser, []domain.Transaction{okTx}, 0)
			return ignoreErr(err)
		}, false},
		{"csv import with accepted", nil, func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactionsCSV(ctx, testUser, []byte("date,category,amount\n2026-10-01,food,1\nbad,food,1\n"), 2)
			return err
		}, true},
		{"csv import all rejected", nil, func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactionsCSV(ctx, testUser, []byte("date,category,amount\nbad,food,1\n"), 2)
			return err
		}, false},
		{"csv import bad file", nil, func(ctx context.Context, s Service) error {
			_, err := s.ImportTransactionsCSV(ctx, testUser, []byte(""), 2)
			return ignoreErr(err)
		}, false},
		{"set budget", nil, func(ctx context.Context, s Service) error {
			return s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 10})
		}, true},
		{"set invalid budget", nil, func(ctx context.Context, s Service) error {
			return ignoreErr(s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 0}))
		}, false},
		{"list transactions", nil, func(ctx context.Context, s Service) error {
			_, err := s.ListTransactions(ctx, testUser)
			return err
		}, false},
		{"export csv", nil, func(ctx context.Context, s Service) error {
			_, err := s.ExportTransactionsCSV(ctx, testUser)
			return err
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			captureLog(t)
			ctx := context.Background()
			inner := newService()
			if tt.budget != nil {
				require.NoError(t, inner.SetBudget(ctx, testUser, *tt.budget))
			}
			fc := newFakeCache()
			s := NewCached(inner, fc)
			// отчёт за интервал уже в кеше, рядом - чужой ключ
			_, err := s.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
			require.NoError(t, err)
			require.NoError(t, fc.SetJSON(ctx, "other:key", 1, time.Minute))
			require.True(t, fc.has("report:summary:1:2026-10-01:2026-10-31"))

			require.NoError(t, tt.op(ctx, s))

			if tt.wantInvalidate {
				assert.Equal(t, []string{reportPrefix}, fc.prefixCalls())
				assert.False(t, fc.has("report:summary:1:2026-10-01:2026-10-31"), "отчёт удалён из кеша")
			} else {
				assert.Empty(t, fc.prefixCalls())
				assert.True(t, fc.has("report:summary:1:2026-10-01:2026-10-31"), "отчёт остался в кеше")
			}
			assert.True(t, fc.has("other:key"), "чужие ключи не трогаются")
		})
	}
}

func ignoreErr(err error) error {
	if err == nil {
		return errors.New("ожидалась ошибка")
	}
	return nil
}

func TestCachedReportRecalculatedAfterWrite(t *testing.T) {
	buf := captureLog(t)
	fc := newFakeCache()
	s := NewCached(newService(), fc)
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
	assert.Equal(t, 3, strings.Count(buf.String(), "cache miss report:summary:1:2026-10-01:2026-10-31"))
}

func TestCachedSetBudgetInvalidatesBothCaches(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	s := NewCached(newService(), fc)
	require.NoError(t, s.SetBudget(context.Background(), testUser, domain.Budget{Category: "food", Limit: 10}))
	assert.Contains(t, fc.deleted, budgetsKey(testUser))
	assert.Equal(t, []string{reportPrefix}, fc.prefixCalls())
}

func TestCachedImportInterruptedStillInvalidates(t *testing.T) {
	for _, csv := range []bool{false, true} {
		t.Run(fmt.Sprintf("csv=%v", csv), func(t *testing.T) {
			captureLog(t)
			fc := newFakeCache()
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "marker"))
			cancel()
			cause := fmt.Errorf("import interrupted: %w", context.Canceled)
			inner := stubService{Service: newService(), summary: domain.ImportSummary{Accepted: 2, Errors: []domain.ImportError{}}, err: cause}
			s := NewCached(inner, fc)

			var summary domain.ImportSummary
			var err error
			if csv {
				summary, err = s.ImportTransactionsCSV(ctx, testUser, []byte("x"), 1)
			} else {
				summary, err = s.ImportTransactions(ctx, testUser, nil, 1)
			}
			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, 2, summary.Accepted, "частичная сводка проходит как есть")
			assert.Equal(t, []string{reportPrefix}, fc.prefixCalls())
			assert.Equal(t, []error{nil}, fc.prefixCtx, "сброс кеша идёт с неотменённым контекстом")
		})
	}
}

func TestCachedInterruptedImportWithoutAcceptedKeepsCache(t *testing.T) {
	captureLog(t)
	fc := newFakeCache()
	inner := stubService{Service: newService(), summary: domain.ImportSummary{Rejected: 1, Errors: []domain.ImportError{{Index: 0, Err: errBoom}}}, err: context.DeadlineExceeded}
	s := NewCached(inner, fc)
	_, err := s.ImportTransactions(context.Background(), testUser, nil, 1)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Empty(t, fc.prefixCalls())
}

func TestCachedInvalidationErrorIsOnlyLogged(t *testing.T) {
	buf := captureLog(t)
	fc := newFakeCache()
	fc.prefixErr = errors.New("redis down")
	s := NewCached(newService(), fc)
	ctx := context.Background()

	_, err := s.AddTransaction(ctx, testUser, domain.Transaction{Amount: 1, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)
	summary, err := s.ImportTransactions(ctx, testUser, []domain.Transaction{{Amount: 1, Category: "food", Date: day(10, 1)}}, 1)
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Accepted)
	require.NoError(t, s.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))
	assert.Equal(t, 3, strings.Count(buf.String(), "cache invalidate report:summary:1:*: redis down"))
}

// hangingCache блокирует сброс до отмены ctx (имитация зависшего Redis).
type hangingCache struct{ Cache }

func (hangingCache) Delete(ctx context.Context, _ ...string) error {
	<-ctx.Done()
	return ctx.Err()
}

func (hangingCache) DeleteByPrefix(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestCachedInvalidationDoesNotBlockWrite: зависший сброс кеша не превращает успешную запись в ошибку
// и не задерживает ответ дольше invalidateTimeout.
func TestCachedInvalidationDoesNotBlockWrite(t *testing.T) {
	svc := NewCached(newSpy().service(), hangingCache{})
	ctx := context.Background()

	start := time.Now()
	_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 5, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)
	assert.Less(t, time.Since(start), invalidateTimeout+500*time.Millisecond)

	start = time.Now()
	require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))
	assert.Less(t, time.Since(start), invalidateTimeout+500*time.Millisecond)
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

// TestCachedReportFastWhenCacheHangs: зависший Redis задерживает отчёт не дольше cacheOpTimeout, запись в него не пробуется.
func TestCachedReportFastWhenCacheHangs(t *testing.T) {
	captureLog(t)
	hc := &hangingGetCache{}
	svc := NewCached(newSpy().service(), hc)
	ctx := context.Background()

	start := time.Now()
	_, err := svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 10))
	require.NoError(t, err)
	assert.Less(t, time.Since(start), cacheOpTimeout+500*time.Millisecond)
	assert.Equal(t, 1, hc.gets)
	assert.Zero(t, hc.sets, "после неудачного чтения запись в кеш не пробуется")

	start = time.Now()
	_, err = svc.ListBudgets(ctx, testUser)
	require.NoError(t, err)
	assert.Less(t, time.Since(start), cacheOpTimeout+500*time.Millisecond)
	assert.Zero(t, hc.sets)
}

// Настоящий кеш на закрытом miniredis (без БД): запись и отчёт проходят успешно и быстро, а не ждут Redis.
func TestCachedWithDeadRedisIsFast(t *testing.T) {
	mr := miniredis.RunT(t)
	c := cache.New(cache.Config{Addr: mr.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	mr.Close()
	svc := NewCached(newSpy().service(), c)
	ctx := context.Background()

	start := time.Now()
	_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 5, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)
	_, err = svc.GetReportSummary(ctx, testUser, day(10, 1), day(10, 31))
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 2*time.Second)
}

// Испорченное значение в кеше - промах: результат берётся из базы и перезаписывает ключ.
func TestCachedCorruptValueIsOverwritten(t *testing.T) {
	mr := miniredis.RunT(t)
	c := cache.New(cache.Config{Addr: mr.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	svc := NewCached(newSpy().service(), c)
	ctx := context.Background()
	from, to := day(10, 1), day(10, 31)
	key := reportKey(testUser, from, to)

	require.NoError(t, mr.Set(key, "{not json"))
	_, err := svc.GetReportSummary(ctx, testUser, from, to)
	require.NoError(t, err)

	var got domain.ReportSummary
	ok, err := c.GetJSON(ctx, key, &got)
	require.NoError(t, err, "ключ должен быть перезаписан корректным JSON")
	assert.True(t, ok)
}
