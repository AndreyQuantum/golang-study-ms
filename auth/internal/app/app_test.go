package app

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/db"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/service"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/testdb"
)

func TestMain(m *testing.M) { testdb.Main(m) }

// withSearchPath добавляет к DSN search_path, чтобы миграции шли в отдельную схему.
func withSearchPath(dsn, schema string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "search_path=" + schema
}

func TestMigrateFromScratchIntoSeparateSchema(t *testing.T) {
	dsn := testdb.DSN(t)
	ctx := context.Background()
	const schema = "auth_migrate_test"

	admin, err := db.Open(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = admin.Close() }()
	_, err = admin.ExecContext(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE; CREATE SCHEMA `+schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.ExecContext(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`) })

	pool, err := db.Open(ctx, withSearchPath(dsn, schema))
	require.NoError(t, err)
	defer func() { _ = pool.Close() }()

	require.NoError(t, Migrate(ctx, pool))
	require.NoError(t, Migrate(ctx, pool), "повторный запуск ничего не делает")

	tables := func() []string {
		rows, err := admin.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = $1 ORDER BY table_name`, schema)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()
		var names []string
		for rows.Next() {
			var n string
			require.NoError(t, rows.Scan(&n))
			names = append(names, n)
		}
		require.NoError(t, rows.Err())
		return names
	}
	assert.Equal(t, []string{"auth_goose_db_version", "users"}, tables(), "своя таблица версий, стандартная goose_db_version не создаётся")

	var version int64
	require.NoError(t, admin.QueryRowContext(ctx,
		`SELECT max(version_id) FROM `+schema+`.auth_goose_db_version WHERE is_applied`).Scan(&version))
	assert.Equal(t, int64(1), version)
}

func TestMigrateCanceled(t *testing.T) {
	pool := testdb.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, Migrate(ctx, pool), context.Canceled)
}

func TestServiceOnPostgres(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	require.NoError(t, Migrate(ctx, pool))

	cfg := Config{JWTSecret: []byte(goodSecret), JWTTTL: time.Hour}
	svc, err := NewService(pool, cfg, service.WithBcryptCost(bcrypt.MinCost))
	require.NoError(t, err)

	u, err := svc.Register(ctx, "A@B.c", "secret123")
	require.NoError(t, err)
	_, err = svc.Register(ctx, "a@b.C", "secret123")
	assert.ErrorIs(t, err, domain.ErrUserExists)

	tok, err := svc.Login(ctx, "a@b.c", "secret123")
	require.NoError(t, err)
	assert.Equal(t, int64(3600), tok.ExpiresIn)
	_, err = svc.Login(ctx, "a@b.c", "wrong-pass")
	assert.ErrorIs(t, err, domain.ErrInvalidCredentials)

	claims, err := svc.ValidateToken(ctx, tok.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, u.ID, claims.UserID)

	var hash string
	require.NoError(t, pool.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = $1`, u.ID).Scan(&hash))
	assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte("secret123")))
}

func TestNewServiceRejectsBadConfig(t *testing.T) {
	_, err := NewService(&sql.DB{}, Config{JWTSecret: nil, JWTTTL: time.Hour})
	assert.Error(t, err)
	_, err = NewService(&sql.DB{}, Config{JWTSecret: []byte(goodSecret)})
	assert.Error(t, err)
}

func TestOpenDBUnreachable(t *testing.T) {
	_, err := OpenDB(context.Background(), "postgres://u:secret@127.0.0.1:1/d?sslmode=disable&connect_timeout=1")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret")
}
