// Package repotest содержит общий контракт-тест для реализаций domain.UserRepository.
// Используется только из _test.go файлов пакетов memory и pg.
package repotest

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/domain"
)

// Factory создаёт чистое хранилище для одного теста.
type Factory func(t *testing.T) domain.UserRepository

func canceled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func RunUserSuite(t *testing.T, newRepo Factory) {
	t.Run("create assigns id and created_at", func(t *testing.T) {
		repo := newRepo(t)
		ctx := context.Background()
		before := time.Now().Add(-time.Minute)

		u, err := repo.Create(ctx, domain.User{Email: "a@b.c", PasswordHash: "hash-1"})
		require.NoError(t, err)
		assert.Positive(t, u.ID)
		assert.Equal(t, "a@b.c", u.Email)
		assert.Equal(t, "hash-1", u.PasswordHash)
		assert.True(t, u.CreatedAt.After(before), "created_at %v", u.CreatedAt)

		u2, err := repo.Create(ctx, domain.User{Email: "d@e.f", PasswordHash: "hash-2"})
		require.NoError(t, err)
		assert.Greater(t, u2.ID, u.ID)
	})

	t.Run("create normalizes email", func(t *testing.T) {
		repo := newRepo(t)
		u, err := repo.Create(context.Background(), domain.User{Email: "  Alice@Example.COM ", PasswordHash: "h"})
		require.NoError(t, err)
		assert.Equal(t, "alice@example.com", u.Email)
	})

	t.Run("duplicate email", func(t *testing.T) {
		tests := []struct {
			name   string
			second string
		}{
			{"same", "a@b.c"},
			{"other case", "A@B.C"},
			{"spaces around", " a@b.c\t"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				repo := newRepo(t)
				ctx := context.Background()
				_, err := repo.Create(ctx, domain.User{Email: "a@b.c", PasswordHash: "h1"})
				require.NoError(t, err)

				_, err = repo.Create(ctx, domain.User{Email: tt.second, PasswordHash: "h2"})
				assert.ErrorIs(t, err, domain.ErrUserExists)

				got, err := repo.GetByEmail(ctx, "a@b.c")
				require.NoError(t, err)
				assert.Equal(t, "h1", got.PasswordHash, "первый пользователь не перезаписан")
			})
		}
	})

	t.Run("get by email", func(t *testing.T) {
		repo := newRepo(t)
		ctx := context.Background()
		created, err := repo.Create(ctx, domain.User{Email: "a@b.c", PasswordHash: "h"})
		require.NoError(t, err)

		tests := []struct {
			name  string
			email string
		}{
			{"exact", "a@b.c"},
			{"upper case", "A@B.C"},
			{"spaces", "  a@b.c "},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got, err := repo.GetByEmail(ctx, tt.email)
				require.NoError(t, err)
				assert.Equal(t, created.ID, got.ID)
				assert.Equal(t, "a@b.c", got.Email)
				assert.Equal(t, "h", got.PasswordHash)
				assert.WithinDuration(t, created.CreatedAt, got.CreatedAt, time.Millisecond)
			})
		}
	})

	t.Run("get unknown", func(t *testing.T) {
		repo := newRepo(t)
		_, err := repo.GetByEmail(context.Background(), "nobody@b.c")
		assert.ErrorIs(t, err, domain.ErrNotFound)
	})

	t.Run("canceled context", func(t *testing.T) {
		repo := newRepo(t)
		_, err := repo.Create(canceled(), domain.User{Email: "a@b.c", PasswordHash: "h"})
		assert.ErrorIs(t, err, context.Canceled)
		_, err = repo.GetByEmail(canceled(), "a@b.c")
		assert.ErrorIs(t, err, context.Canceled)

		_, err = repo.GetByEmail(context.Background(), "a@b.c")
		assert.ErrorIs(t, err, domain.ErrNotFound, "отменённый Create ничего не записал")
	})

	t.Run("concurrent create of one email", func(t *testing.T) {
		repo := newRepo(t)
		const n = 8
		var wg sync.WaitGroup
		errs := make([]error, n)
		for i := range n {
			wg.Go(func() {
				_, errs[i] = repo.Create(context.Background(), domain.User{Email: "Same@B.c" + strings.Repeat(" ", i), PasswordHash: "h"})
			})
		}
		wg.Wait()
		ok, exists := 0, 0
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case assert.ErrorIs(t, err, domain.ErrUserExists):
				exists++
			}
		}
		assert.Equal(t, 1, ok)
		assert.Equal(t, n-1, exists)
	})
}
