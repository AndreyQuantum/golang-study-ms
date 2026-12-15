// Package memory - реализация domain.Repos и domain.TxManager в памяти.
// Нужна для юнит-тестов сервиса и для работы без БД.
package memory

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

// budgetKey - бюджет уникален в пределах пользователя.
type budgetKey struct {
	userID   int64
	category string
}

// Store держит бюджеты и расходы под одним mutex.
type Store struct {
	mu       sync.Mutex
	budgets  map[budgetKey]domain.Budget
	expenses []domain.Transaction
	revs     map[int64]int64
}

var _ domain.TxManager = (*Store)(nil)

func New() *Store {
	return &Store{budgets: map[budgetKey]domain.Budget{}, revs: map[int64]int64{}}
}

// Repos возвращает репозитории для вызовов вне транзакции: каждый метод сам берёт mutex.
func (s *Store) Repos() domain.Repos {
	return s.repos(false)
}

func (s *Store) repos(locked bool) domain.Repos {
	return domain.Repos{
		Budgets:   &budgetRepo{s: s, locked: locked},
		Expenses:  &expenseRepo{s: s, locked: locked},
		Revisions: &revisionRepo{s: s, locked: locked},
	}
}

// WithinTx держит mutex на всё время fn, поэтому проверка лимита и вставка атомарны.
// Ограничения: отката нет, а вложенный WithinTx приведёт к deadlock - внутри fn пользуйтесь
// только переданными repos. Сервис делает запись (Expenses.Add, Budgets.Upsert) и сразу за ней Revisions.Bump;
// чтобы между ними запись не осталась без ревизии, Bump внутри транзакции не проверяет ctx
// и после уже сделанной записи в памяти упасть не может.
func (s *Store) WithinTx(ctx context.Context, fn func(ctx context.Context, repos domain.Repos) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return fn(ctx, s.repos(true))
}

func (s *Store) lock(locked bool) func() {
	if locked {
		return func() {}
	}
	s.mu.Lock()
	return s.mu.Unlock
}

func dayUTC(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

type budgetRepo struct {
	s      *Store
	locked bool
}

func (r *budgetRepo) Upsert(ctx context.Context, userID int64, b domain.Budget) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer r.s.lock(r.locked)()
	b.UserID = userID
	r.s.budgets[budgetKey{userID, b.Category}] = b
	return nil
}

func (r *budgetRepo) GetByCategory(ctx context.Context, userID int64, category string) (domain.Budget, error) {
	if err := ctx.Err(); err != nil {
		return domain.Budget{}, err
	}
	defer r.s.lock(r.locked)()
	b, ok := r.s.budgets[budgetKey{userID, category}]
	if !ok {
		return domain.Budget{}, domain.ErrNotFound
	}
	return b, nil
}

// GetByCategoryForUpdate: блокировка уже держится mutex'ом транзакции.
func (r *budgetRepo) GetByCategoryForUpdate(ctx context.Context, userID int64, category string) (domain.Budget, error) {
	return r.GetByCategory(ctx, userID, category)
}

func (r *budgetRepo) List(ctx context.Context, userID int64) ([]domain.Budget, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defer r.s.lock(r.locked)()
	result := []domain.Budget{}
	for k, b := range r.s.budgets {
		if k.userID == userID {
			result = append(result, b)
		}
	}
	slices.SortFunc(result, func(a, b domain.Budget) int { return strings.Compare(a.Category, b.Category) })
	return result, nil
}

type expenseRepo struct {
	s      *Store
	locked bool
}

func (r *expenseRepo) Add(ctx context.Context, userID int64, t domain.Transaction) (domain.Transaction, error) {
	if err := ctx.Err(); err != nil {
		return domain.Transaction{}, err
	}
	defer r.s.lock(r.locked)()
	t.ID = len(r.s.expenses) + 1
	t.UserID = userID
	r.s.expenses = append(r.s.expenses, t)
	return t, nil
}

func (r *expenseRepo) List(ctx context.Context, userID int64) ([]domain.Transaction, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defer r.s.lock(r.locked)()
	result := []domain.Transaction{}
	for _, t := range r.s.expenses {
		if t.UserID == userID {
			result = append(result, t)
		}
	}
	return result, nil
}

func (r *expenseRepo) SumByCategory(ctx context.Context, userID int64, category string) (domain.Money, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	defer r.s.lock(r.locked)()
	var sum domain.Money
	for _, t := range r.s.expenses {
		if t.UserID == userID && t.Category == category {
			sum += domain.MoneyFromFloat(t.Amount)
		}
	}
	return sum, nil
}

func (r *expenseRepo) TotalsByCategory(ctx context.Context, userID int64, from, to time.Time) ([]domain.CategoryTotal, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	from, to = dayUTC(from), dayUTC(to)
	defer r.s.lock(r.locked)()
	sums := map[string]domain.Money{}
	for _, t := range r.s.expenses {
		day := dayUTC(t.Date)
		if t.UserID != userID || day.Before(from) || day.After(to) {
			continue
		}
		sums[t.Category] += domain.MoneyFromFloat(t.Amount)
	}
	result := make([]domain.CategoryTotal, 0, len(sums))
	for _, category := range slices.Sorted(maps.Keys(sums)) {
		result = append(result, domain.CategoryTotal{Category: category, Total: sums[category].Float()})
	}
	return result, nil
}

func (r *expenseRepo) Categories(ctx context.Context, userID int64, from, to time.Time) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	from, to = dayUTC(from), dayUTC(to)
	defer r.s.lock(r.locked)()
	set := map[string]struct{}{}
	for _, t := range r.s.expenses {
		day := dayUTC(t.Date)
		if t.UserID != userID || day.Before(from) || day.After(to) {
			continue
		}
		set[t.Category] = struct{}{}
	}
	result := slices.Sorted(maps.Keys(set))
	if result == nil {
		result = []string{}
	}
	return result, nil
}

func (r *expenseRepo) SumByCategoryBetween(ctx context.Context, userID int64, category string, from, to time.Time) (domain.Money, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	from, to = dayUTC(from), dayUTC(to)
	defer r.s.lock(r.locked)()
	var sum domain.Money
	for _, t := range r.s.expenses {
		day := dayUTC(t.Date)
		if t.UserID != userID || t.Category != category || day.Before(from) || day.After(to) {
			continue
		}
		sum += domain.MoneyFromFloat(t.Amount)
	}
	return sum, nil
}

type revisionRepo struct {
	s      *Store
	locked bool
}

func (r *revisionRepo) Bump(ctx context.Context, userID int64) error {
	// внутри WithinTx (locked) отката нет, поэтому ctx не проверяем: запись перед Bump уже сделана
	if err := ctx.Err(); err != nil && !r.locked {
		return err
	}
	defer r.s.lock(r.locked)()
	r.s.revs[userID]++
	return nil
}

func (r *revisionRepo) Get(ctx context.Context, userID int64) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	defer r.s.lock(r.locked)()
	return r.s.revs[userID], nil
}
