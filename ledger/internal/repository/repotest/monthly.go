// Файл содержит не контракт репозитория, а сценарии поведения сервиса (помесячный лимит), которые гоняются на
// реальной Postgres теми же тестами, что и на памяти; поэтому пакет импортирует internal/service.

package repotest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
)

func fptr(v float64) *float64 { return &v }

func date(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// RunMonthlyBudgetSuite проверяет помесячный лимит бюджета через сервис поверх реального хранилища:
// проверка лимита и отчёт должны давать согласованные результаты для памяти и PostgreSQL.
func RunMonthlyBudgetSuite(t *testing.T, newRepos Factory) {
	newSvc := func(t *testing.T) service.Service {
		repos, tx := newRepos(t)
		return service.New(repos, tx)
	}
	ctx := context.Background()
	add := func(svc service.Service, amount float64, d time.Time) error {
		_, err := svc.AddTransaction(ctx, userA, domain.Transaction{Amount: amount, Category: "food", Date: d})
		return err
	}

	t.Run("spend in October does not block November", func(t *testing.T) {
		svc := newSvc(t)
		require.NoError(t, svc.SetBudget(ctx, userA, domain.Budget{Category: "food", Limit: 100}))
		require.NoError(t, add(svc, 100, date(2026, time.October, 15)))
		require.ErrorIs(t, add(svc, 1, date(2026, time.October, 31)), domain.ErrBudgetExceeded)
		require.NoError(t, add(svc, 100, date(2026, time.November, 1)))
		require.ErrorIs(t, add(svc, 0.01, date(2026, time.November, 30)), domain.ErrBudgetExceeded)
	})

	t.Run("month boundaries and year change", func(t *testing.T) {
		svc := newSvc(t)
		require.NoError(t, svc.SetBudget(ctx, userA, domain.Budget{Category: "food", Limit: 50}))
		require.NoError(t, add(svc, 50, date(2026, time.December, 31)))
		require.NoError(t, add(svc, 50, date(2027, time.January, 1)))
		require.NoError(t, add(svc, 50, date(2027, time.February, 28)))
		require.ErrorIs(t, add(svc, 1, date(2027, time.January, 31)), domain.ErrBudgetExceeded)
		// прошлое тоже считается по своему месяцу
		require.ErrorIs(t, add(svc, 1, date(2026, time.December, 1)), domain.ErrBudgetExceeded)
	})

	t.Run("report budget is limit times months touched", func(t *testing.T) {
		svc := newSvc(t)
		require.NoError(t, svc.SetBudget(ctx, userA, domain.Budget{Category: "food", Limit: 100}))
		require.NoError(t, add(svc, 100, date(2026, time.October, 5)))
		require.NoError(t, add(svc, 60, date(2026, time.November, 5)))
		require.NoError(t, add(svc, 40, date(2026, time.December, 31)))

		tests := []struct {
			name     string
			from, to time.Time
			total    float64
			budget   float64
			percent  float64
		}{
			{"one month", date(2026, time.October, 1), date(2026, time.October, 31), 100, 100, 100},
			{"november", date(2026, time.November, 1), date(2026, time.November, 30), 60, 100, 60},
			{"quarter", date(2026, time.October, 1), date(2026, time.December, 31), 200, 300, 66.67},
			{"single day", date(2026, time.October, 5), date(2026, time.October, 5), 100, 100, 100},
			{"two months by boundary dates", date(2026, time.October, 31), date(2026, time.November, 1), 0, 200, 0},
			{"year change", date(2026, time.December, 31), date(2027, time.January, 1), 40, 200, 20},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				rep, err := svc.GetReportSummary(ctx, userA, tt.from, tt.to)
				require.NoError(t, err)
				require.Len(t, rep.Categories, 1)
				assert.Equal(t, domain.CategoryTotal{Category: "food", Total: tt.total,
					Budget: fptr(tt.budget), PercentOfBudget: fptr(tt.percent)}, rep.Categories[0])
			})
		}
	})

	t.Run("concurrent adds stay within monthly limit", func(t *testing.T) {
		svc := newSvc(t)
		require.NoError(t, svc.SetBudget(ctx, userA, domain.Budget{Category: "food", Limit: 10}))
		var (
			wg      sync.WaitGroup
			mu      sync.Mutex
			okOct   int
			okNov   int
			failure []error
		)
		for i := range 60 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				d := date(2026, time.October, 10)
				if i%2 == 1 {
					d = date(2026, time.November, 10)
				}
				err := add(svc, 1, d)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil && i%2 == 0:
					okOct++
				case err == nil:
					okNov++
				case !errors.Is(err, domain.ErrBudgetExceeded):
					failure = append(failure, err)
				}
			}()
		}
		wg.Wait()
		require.Empty(t, failure)
		assert.Equal(t, 10, okOct)
		assert.Equal(t, 10, okNov)
	})

	t.Run("import follows the monthly rule", func(t *testing.T) {
		svc := newSvc(t)
		require.NoError(t, svc.SetBudget(ctx, userA, domain.Budget{Category: "food", Limit: 10}))
		var txs []domain.Transaction
		for range 12 {
			txs = append(txs, domain.Transaction{Amount: 1, Category: "food", Date: date(2026, time.October, 3)})
		}
		for range 12 {
			txs = append(txs, domain.Transaction{Amount: 1, Category: "food", Date: date(2026, time.November, 3)})
		}
		sum, err := svc.ImportTransactions(ctx, userA, txs, 4)
		require.NoError(t, err)
		assert.Equal(t, 20, sum.Accepted)
		assert.Equal(t, 4, sum.Rejected)
	})
}
