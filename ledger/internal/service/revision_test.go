package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/memory"
)

func revisionOf(t *testing.T, st *memory.Store, userID int64) int64 {
	t.Helper()
	rev, err := st.Repos().Revisions.Get(context.Background(), userID)
	require.NoError(t, err)
	return rev
}

func TestWritesBumpRevision(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	svc := New(st.Repos(), st)
	require.Zero(t, revisionOf(t, st, testUser))

	require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))
	assert.EqualValues(t, 1, revisionOf(t, st, testUser), "SetBudget поднимает ревизию")

	_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 10, Category: "food", Date: day(10, 1)})
	require.NoError(t, err)
	assert.EqualValues(t, 2, revisionOf(t, st, testUser), "AddTransaction поднимает ревизию")

	assert.Zero(t, revisionOf(t, st, otherUser), "чужая ревизия не меняется")
}

func TestRejectedWriteDoesNotBumpRevision(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	svc := New(st.Repos(), st)
	require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))
	before := revisionOf(t, st, testUser)

	_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 101, Category: "food", Date: day(10, 1)})
	require.ErrorIs(t, err, domain.ErrBudgetExceeded)
	_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: -1, Category: "food", Date: day(10, 1)})
	require.Error(t, err)
	require.Error(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 0}))
	require.Error(t, svc.SetBudget(ctx, 0, domain.Budget{Category: "food", Limit: 1}))

	assert.Equal(t, before, revisionOf(t, st, testUser))
}

func TestImportBumpsRevisionPerAccepted(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	svc := New(st.Repos(), st)
	txs := importTxs(5, "food", 1)
	txs = append(txs, domain.Transaction{Amount: -1, Category: "food", Date: day(10, 1)}) // отклонена валидацией

	summary, err := svc.ImportTransactions(ctx, testUser, txs, 3)
	require.NoError(t, err)
	require.Equal(t, 5, summary.Accepted)
	assert.EqualValues(t, 5, revisionOf(t, st, testUser), "ревизия растёт на число принятых")
}

// failingRevisions - Bump всегда падает.
type failingRevisions struct {
	domain.RevisionRepository
	err error
}

func (f failingRevisions) Bump(context.Context, int64) error { return f.err }

func TestBumpFailureIsRevisionError(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	st := memory.New()
	// Revisions вне транзакции остаётся рабочим: Bump падает только внутри WithinTx. Если бы SetBudget или AddTransaction
	// поднимали ревизию мимо транзакции, ошибки бы не было и тест упал.
	svc := New(st.Repos(), failingTx{st: st, err: boom})

	err := svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100})
	var re *RevisionError
	require.ErrorAs(t, err, &re)
	assert.Equal(t, testUser, re.UserID)
	assert.ErrorIs(t, err, ErrRevisionBump)
	assert.ErrorIs(t, err, boom)

	_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 1, Category: "food", Date: day(10, 1)})
	assert.ErrorIs(t, err, ErrRevisionBump)

	assert.False(t, errors.Is(domain.ErrBudgetExceeded, ErrRevisionBump))
}

// failingTx подменяет Revisions внутри транзакции памяти.
type failingTx struct {
	st  *memory.Store
	err error
}

func (f failingTx) WithinTx(ctx context.Context, fn func(context.Context, domain.Repos) error) error {
	return f.st.WithinTx(ctx, func(ctx context.Context, r domain.Repos) error {
		r.Revisions = failingRevisions{RevisionRepository: r.Revisions, err: f.err}
		return fn(ctx, r)
	})
}
