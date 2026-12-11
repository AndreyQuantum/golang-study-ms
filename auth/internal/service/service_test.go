package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/repository/memory"
	"github.com/AndreyQuantum/golang-study-ms/auth/token"
)

var (
	secret = []byte("0123456789abcdef0123456789abcdef")
	t0     = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
)

// clock - управляемые часы для Issuer.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

type fixture struct {
	svc   Service
	users *memory.Store
	clock *clock
}

func newFixture(t *testing.T, users domain.UserRepository) fixture {
	t.Helper()
	c := &clock{now: t0}
	iss, err := token.NewIssuer(secret, 24*time.Hour, token.WithNow(c.Now))
	require.NoError(t, err)
	store, _ := users.(*memory.Store)
	if users == nil {
		store = memory.New()
		users = store
	}
	return fixture{svc: New(users, iss, WithBcryptCost(bcrypt.MinCost)), users: store, clock: c}
}

func canceled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestRegister(t *testing.T) {
	tests := []struct {
		name      string
		email     string
		password  string
		wantEmail string
		wantField string
	}{
		{"valid", "a@b.c", "secret123", "a@b.c", ""},
		{"email normalized", "  Alice@Example.COM ", "secret123", "alice@example.com", ""},
		{"invalid email", "not-an-email", "secret123", "", "email"},
		{"empty email", "", "secret123", "", "email"},
		{"short password", "a@b.c", "short", "", "password"},
		{"too long password", "a@b.c", strings.Repeat("x", 73), "", "password"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, nil)
			u, err := f.svc.Register(context.Background(), tt.email, tt.password)
			if tt.wantField != "" {
				var ve *domain.ValidationError
				require.True(t, errors.As(err, &ve), "want *ValidationError, got %v", err)
				assert.Equal(t, tt.wantField, ve.Field)
				return
			}
			require.NoError(t, err)
			assert.Positive(t, u.ID)
			assert.Equal(t, tt.wantEmail, u.Email)

			stored, err := f.users.GetByEmail(context.Background(), tt.wantEmail)
			require.NoError(t, err)
			assert.NotEqual(t, tt.password, stored.PasswordHash, "пароль не хранится открытым")
			require.NoError(t, bcrypt.CompareHashAndPassword([]byte(stored.PasswordHash), []byte(tt.password)))
			cost, err := bcrypt.Cost([]byte(stored.PasswordHash))
			require.NoError(t, err)
			assert.Equal(t, bcrypt.MinCost, cost)
		})
	}
}

func TestRegisterDuplicate(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	_, err := f.svc.Register(ctx, "a@b.c", "secret123")
	require.NoError(t, err)

	for _, email := range []string{"a@b.c", "A@B.C", " a@b.c "} {
		_, err = f.svc.Register(ctx, email, "other-password")
		assert.ErrorIs(t, err, domain.ErrUserExists, email)
	}
}

func TestRegisterDefaultCost(t *testing.T) {
	iss, err := token.NewIssuer(secret, time.Hour)
	require.NoError(t, err)
	users := memory.New()
	svc := New(users, iss)
	_, err = svc.Register(context.Background(), "a@b.c", "secret123")
	require.NoError(t, err)

	stored, err := users.GetByEmail(context.Background(), "a@b.c")
	require.NoError(t, err)
	cost, err := bcrypt.Cost([]byte(stored.PasswordHash))
	require.NoError(t, err)
	assert.Equal(t, bcrypt.DefaultCost, cost)
}

func TestLogin(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	user, err := f.svc.Register(ctx, "a@b.c", "secret123")
	require.NoError(t, err)

	tests := []struct {
		name     string
		email    string
		password string
		wantErr  error
	}{
		{"valid", "a@b.c", "secret123", nil},
		{"email in other case", " A@B.C ", "secret123", nil},
		{"wrong password", "a@b.c", "secret124", domain.ErrInvalidCredentials},
		{"password in other case", "a@b.c", "SECRET123", domain.ErrInvalidCredentials},
		{"empty password", "a@b.c", "", domain.ErrInvalidCredentials},
		{"too long password", "a@b.c", "secret123" + strings.Repeat("x", 70), domain.ErrInvalidCredentials},
		{"unknown email", "nobody@b.c", "secret123", domain.ErrInvalidCredentials},
		{"malformed email", "not-an-email", "secret123", domain.ErrInvalidCredentials},
		{"empty email", "", "", domain.ErrInvalidCredentials},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tok, err := f.svc.Login(ctx, tt.email, tt.password)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Equal(t, "invalid email or password", err.Error(), "одинаковый текст для всех отказов")
				assert.Empty(t, tok.AccessToken)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "Bearer", tok.TokenType)
			assert.Equal(t, int64(86400), tok.ExpiresIn)
			assert.Equal(t, t0.Add(24*time.Hour), tok.ExpiresAt)

			claims, err := token.Verify(secret, tok.AccessToken, t0.Add(time.Minute))
			require.NoError(t, err)
			assert.Equal(t, user.ID, claims.UserID)
			assert.Equal(t, "a@b.c", claims.Email)
		})
	}
}

// failingRepo - хранилище, которое всегда отвечает ошибкой.
type failingRepo struct{ err error }

func (r failingRepo) Create(context.Context, domain.User) (domain.User, error) {
	return domain.User{}, r.err
}

func (r failingRepo) GetByEmail(context.Context, string) (domain.User, error) {
	return domain.User{}, r.err
}

func TestStorageErrorsAreNotMaskedAsCredentials(t *testing.T) {
	boom := errors.New("connection refused")
	f := newFixture(t, failingRepo{err: boom})

	_, err := f.svc.Login(context.Background(), "a@b.c", "secret123")
	require.ErrorIs(t, err, boom)
	assert.NotErrorIs(t, err, domain.ErrInvalidCredentials)

	_, err = f.svc.Register(context.Background(), "a@b.c", "secret123")
	require.ErrorIs(t, err, boom)
}

func TestValidateToken(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	user, err := f.svc.Register(ctx, "a@b.c", "secret123")
	require.NoError(t, err)
	tok, err := f.svc.Login(ctx, "a@b.c", "secret123")
	require.NoError(t, err)

	foreign, err := token.NewIssuer([]byte("ffffffffffffffffffffffffffffffff"), time.Hour, token.WithNow(f.clock.Now))
	require.NoError(t, err)
	foreignRaw, _, err := foreign.Issue(user.ID, "a@b.c")
	require.NoError(t, err)

	tests := []struct {
		name    string
		raw     string
		now     time.Time
		wantErr bool
	}{
		{"valid", tok.AccessToken, t0.Add(time.Hour), false},
		{"expired", tok.AccessToken, t0.Add(25 * time.Hour), true},
		{"garbage", "garbage", t0, true},
		{"empty", "", t0, true},
		{"foreign secret", foreignRaw, t0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.clock.now = tt.now
			claims, err := f.svc.ValidateToken(ctx, tt.raw)
			if tt.wantErr {
				require.ErrorIs(t, err, domain.ErrInvalidToken)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, user.ID, claims.UserID)
			assert.Equal(t, "a@b.c", claims.Email)
		})
	}
}

func TestCanceledContext(t *testing.T) {
	f := newFixture(t, nil)
	_, err := f.svc.Register(context.Background(), "a@b.c", "secret123")
	require.NoError(t, err)
	tok, err := f.svc.Login(context.Background(), "a@b.c", "secret123")
	require.NoError(t, err)

	_, err = f.svc.Register(canceled(), "new@b.c", "secret123")
	assert.ErrorIs(t, err, context.Canceled)
	_, err = f.svc.Login(canceled(), "a@b.c", "secret123")
	assert.ErrorIs(t, err, context.Canceled)
	_, err = f.svc.ValidateToken(canceled(), tok.AccessToken)
	assert.ErrorIs(t, err, context.Canceled)

	_, err = f.users.GetByEmail(context.Background(), "new@b.c")
	assert.ErrorIs(t, err, domain.ErrNotFound)
}
