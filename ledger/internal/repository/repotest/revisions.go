package repotest

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

// RunRevisionSuite проверяет контракт domain.RevisionRepository. Откат Bump вместе с транзакцией проверяет
// только pg (в памяти отката нет).
func RunRevisionSuite(t *testing.T, newRepos Factory) {
	t.Run("zero without bumps", func(t *testing.T) {
		repos, _ := newRepos(t)
		rev, err := repos.Revisions.Get(context.Background(), userA)
		require.NoError(t, err)
		assert.Zero(t, rev)
	})

	t.Run("bump grows by one", func(t *testing.T) {
		repos, _ := newRepos(t)
		ctx := context.Background()
		for want := int64(1); want <= 3; want++ {
			require.NoError(t, repos.Revisions.Bump(ctx, userA))
			rev, err := repos.Revisions.Get(ctx, userA)
			require.NoError(t, err)
			assert.Equal(t, want, rev)
		}
	})

	t.Run("users are independent", func(t *testing.T) {
		repos, _ := newRepos(t)
		ctx := context.Background()
		require.NoError(t, repos.Revisions.Bump(ctx, userA))
		require.NoError(t, repos.Revisions.Bump(ctx, userA))
		require.NoError(t, repos.Revisions.Bump(ctx, userB))

		a, err := repos.Revisions.Get(ctx, userA)
		require.NoError(t, err)
		b, err := repos.Revisions.Get(ctx, userB)
		require.NoError(t, err)
		assert.Equal(t, int64(2), a)
		assert.Equal(t, int64(1), b)
	})

	t.Run("bump inside tx is visible after commit", func(t *testing.T) {
		repos, tx := newRepos(t)
		ctx := context.Background()
		require.NoError(t, tx.WithinTx(ctx, func(ctx context.Context, r domain.Repos) error {
			return r.Revisions.Bump(ctx, userA)
		}))
		rev, err := repos.Revisions.Get(ctx, userA)
		require.NoError(t, err)
		assert.Equal(t, int64(1), rev)
	})

	t.Run("concurrent bumps are not lost", func(t *testing.T) {
		repos, tx := newRepos(t)
		ctx := context.Background()
		const workers = 20
		var wg sync.WaitGroup
		errs := make(chan error, workers)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- tx.WithinTx(ctx, func(ctx context.Context, r domain.Repos) error {
					return r.Revisions.Bump(ctx, userA)
				})
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		rev, err := repos.Revisions.Get(ctx, userA)
		require.NoError(t, err)
		assert.Equal(t, int64(workers), rev)
	})

	t.Run("canceled context", func(t *testing.T) {
		repos, _ := newRepos(t)
		assert.Error(t, repos.Revisions.Bump(canceled(), userA))
		_, err := repos.Revisions.Get(canceled(), userA)
		assert.Error(t, err)
	})
}
