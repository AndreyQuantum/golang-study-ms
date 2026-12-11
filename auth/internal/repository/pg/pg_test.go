package pg

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/repository/repotest"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/testdb"
)

func TestMain(m *testing.M) { testdb.Main(m) }

func TestUserRepository(t *testing.T) {
	repotest.RunUserSuite(t, func(t *testing.T) domain.UserRepository { return New(testdb.Open(t)) })
}

func TestEmailStoredNormalized(t *testing.T) {
	pool := testdb.Open(t)
	repo := New(pool)
	ctx := context.Background()
	_, err := repo.Create(ctx, domain.User{Email: " Mixed@Case.ORG ", PasswordHash: "h"})
	require.NoError(t, err)

	var stored string
	require.NoError(t, pool.QueryRowContext(ctx, `SELECT email FROM users`).Scan(&stored))
	assert.Equal(t, "mixed@case.org", stored)
}
