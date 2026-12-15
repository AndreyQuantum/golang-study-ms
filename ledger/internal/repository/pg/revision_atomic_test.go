package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
)

// failingBumpTx подменяет Revisions внутри настоящей транзакции PostgreSQL: Bump падает, остальное идёт как обычно.
type failingBumpTx struct {
	s   *Store
	err error
}

type failingBumpRevisions struct {
	domain.RevisionRepository
	err error
}

func (f failingBumpRevisions) Bump(context.Context, int64) error { return f.err }

func (f failingBumpTx) WithinTx(ctx context.Context, fn func(context.Context, domain.Repos) error) error {
	return f.s.WithinTx(ctx, func(ctx context.Context, r domain.Repos) error {
		r.Revisions = failingBumpRevisions{RevisionRepository: r.Revisions, err: f.err}
		return fn(ctx, r)
	})
}

// TestBumpFailureRollsBackWrite: ошибка Bump откатывает саму запись (бюджет, расход), и ревизия не растёт. Иначе данные
// изменились бы, а кеш остался на старой ревизии и отдавал устаревший отчёт до конца TTL.
func TestBumpFailureRollsBackWrite(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	boom := errors.New("bump failed")
	// Revisions вне транзакции рабочий: если сервис поднимет ревизию мимо транзакции, ошибки не будет и тест упадёт
	svc := service.New(s.Repos(), failingBumpTx{s: s, err: boom})

	err := svc.SetBudget(ctx, 1, domain.Budget{Category: "food", Limit: 100})
	require.ErrorIs(t, err, service.ErrRevisionBump)
	require.ErrorIs(t, err, boom)

	_, err = svc.AddTransaction(ctx, 1, domain.Transaction{Amount: 10, Category: "food", Date: day(10, 1)})
	require.ErrorIs(t, err, service.ErrRevisionBump)

	budgets, err := s.Repos().Budgets.List(ctx, 1)
	require.NoError(t, err)
	assert.Empty(t, budgets, "бюджет откатан вместе с Bump")
	expenses, err := s.Repos().Expenses.List(ctx, 1)
	require.NoError(t, err)
	assert.Empty(t, expenses, "расход откатан вместе с Bump")
	rev, err := s.Repos().Revisions.Get(ctx, 1)
	require.NoError(t, err)
	assert.Zero(t, rev)
}
