package grpcserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/repository/memory"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/service"
	"github.com/AndreyQuantum/golang-study-ms/auth/token"
)

var secret = []byte("0123456789abcdef0123456789abcdef")

// startServer поднимает gRPC-сервер на bufconn и возвращает клиента к нему.
func startServer(t *testing.T, users domain.UserRepository) authv1.AuthServiceClient {
	t.Helper()
	iss, err := token.NewIssuer(secret, 24*time.Hour)
	require.NoError(t, err)
	svc := service.New(users, iss, service.WithBcryptCost(bcrypt.MinCost))

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	authv1.RegisterAuthServiceServer(srv, New(svc))
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return authv1.NewAuthServiceClient(conn)
}

func requireStatus(t *testing.T, err error, code codes.Code, msg string) {
	t.Helper()
	st, ok := status.FromError(err)
	require.True(t, ok, "not a gRPC status: %v", err)
	assert.Equal(t, code, st.Code())
	assert.Equal(t, msg, st.Message())
}

func TestFullCycle(t *testing.T) {
	client := startServer(t, memory.New())
	ctx := context.Background()

	reg, err := client.Register(ctx, &authv1.RegisterRequest{Email: " A@B.c ", Password: "secret123"})
	require.NoError(t, err)
	assert.Positive(t, reg.GetUserId())
	assert.Equal(t, "a@b.c", reg.GetEmail())

	login, err := client.Login(ctx, &authv1.LoginRequest{Email: "a@b.c", Password: "secret123"})
	require.NoError(t, err)
	assert.NotEmpty(t, login.GetAccessToken())
	assert.Equal(t, "Bearer", login.GetTokenType())
	assert.Equal(t, int64(86400), login.GetExpiresIn())

	v, err := client.ValidateToken(ctx, &authv1.ValidateTokenRequest{Token: login.GetAccessToken()})
	require.NoError(t, err)
	assert.Equal(t, reg.GetUserId(), v.GetUserId())
	assert.Equal(t, "a@b.c", v.GetEmail())

	// тот же токен проверяется локально публичным пакетом token, как это делает gateway
	claims, err := token.Verify(secret, login.GetAccessToken(), time.Now())
	require.NoError(t, err)
	assert.Equal(t, reg.GetUserId(), claims.UserID)
}

func TestRegisterErrors(t *testing.T) {
	client := startServer(t, memory.New())
	ctx := context.Background()
	_, err := client.Register(ctx, &authv1.RegisterRequest{Email: "a@b.c", Password: "secret123"})
	require.NoError(t, err)

	tests := []struct {
		name     string
		email    string
		password string
		code     codes.Code
		msg      string
	}{
		{"duplicate", "a@b.c", "secret123", codes.AlreadyExists, "user already exists"},
		{"duplicate other case", "A@B.C", "another-pass", codes.AlreadyExists, "user already exists"},
		{"invalid email", "not-an-email", "secret123", codes.InvalidArgument, "email is invalid"},
		{"empty email", "", "secret123", codes.InvalidArgument, "email must not be empty"},
		{"short password", "new@b.c", "short", codes.InvalidArgument, "password must be at least 8 characters"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := client.Register(ctx, &authv1.RegisterRequest{Email: tt.email, Password: tt.password})
			requireStatus(t, err, tt.code, tt.msg)
		})
	}
}

func TestLoginErrors(t *testing.T) {
	client := startServer(t, memory.New())
	ctx := context.Background()
	_, err := client.Register(ctx, &authv1.RegisterRequest{Email: "a@b.c", Password: "secret123"})
	require.NoError(t, err)

	tests := []struct {
		name     string
		email    string
		password string
	}{
		{"wrong password", "a@b.c", "wrong-password"},
		{"unknown email", "nobody@b.c", "secret123"},
		{"malformed email", "nope", "secret123"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := client.Login(ctx, &authv1.LoginRequest{Email: tt.email, Password: tt.password})
			requireStatus(t, err, codes.Unauthenticated, "invalid email or password")
		})
	}
}

func TestValidateTokenErrors(t *testing.T) {
	client := startServer(t, memory.New())
	ctx := context.Background()

	expiredIss, err := token.NewIssuer(secret, time.Hour, token.WithNow(func() time.Time { return time.Now().Add(-2 * time.Hour) }))
	require.NoError(t, err)
	expired, _, err := expiredIss.Issue(1, "a@b.c")
	require.NoError(t, err)
	foreignIss, err := token.NewIssuer([]byte("ffffffffffffffffffffffffffffffff"), time.Hour)
	require.NoError(t, err)
	foreign, _, err := foreignIss.Issue(1, "a@b.c")
	require.NoError(t, err)

	for name, raw := range map[string]string{"garbage": "garbage", "empty": "", "expired": expired, "foreign secret": foreign} {
		t.Run(name, func(t *testing.T) {
			_, err := client.ValidateToken(ctx, &authv1.ValidateTokenRequest{Token: raw})
			requireStatus(t, err, codes.Unauthenticated, "invalid token")
		})
	}
}

// failingRepo - хранилище, которое всегда отвечает ошибкой err.
type failingRepo struct{ err error }

func (r failingRepo) Create(context.Context, domain.User) (domain.User, error) {
	return domain.User{}, r.err
}

func (r failingRepo) GetByEmail(context.Context, string) (domain.User, error) {
	return domain.User{}, r.err
}

func TestInternalErrorsDoNotLeak(t *testing.T) {
	client := startServer(t, failingRepo{err: errors.New("dial tcp 10.0.0.5:5432: password=hunter2")})
	ctx := context.Background()

	_, err := client.Register(ctx, &authv1.RegisterRequest{Email: "a@b.c", Password: "secret123"})
	requireStatus(t, err, codes.Internal, "internal error")
	_, err = client.Login(ctx, &authv1.LoginRequest{Email: "a@b.c", Password: "secret123"})
	requireStatus(t, err, codes.Internal, "internal error")
}

func TestToStatus(t *testing.T) {
	tests := []struct {
		name string
		err  error
		code codes.Code
		msg  string
	}{
		{"validation", fmt.Errorf("wrap: %w", &domain.ValidationError{Field: "email", Message: "email is invalid"}), codes.InvalidArgument, "email is invalid"},
		{"exists", domain.ErrUserExists, codes.AlreadyExists, "user already exists"},
		{"credentials", domain.ErrInvalidCredentials, codes.Unauthenticated, "invalid email or password"},
		{"token", fmt.Errorf("%w: %w", domain.ErrInvalidToken, token.ErrExpired), codes.Unauthenticated, "invalid token"},
		{"canceled", fmt.Errorf("get user: %w", context.Canceled), codes.Canceled, "context canceled"},
		{"deadline", fmt.Errorf("get user: %w", context.DeadlineExceeded), codes.DeadlineExceeded, "context deadline exceeded"},
		{"other", errors.New("secret detail"), codes.Internal, "internal error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireStatus(t, toStatus(tt.err), tt.code, tt.msg)
		})
	}
}

func TestDeadlineFromClient(t *testing.T) {
	client := startServer(t, failingRepo{err: fmt.Errorf("select user: %w", context.DeadlineExceeded)})
	_, err := client.Login(context.Background(), &authv1.LoginRequest{Email: "a@b.c", Password: "secret123"})
	requireStatus(t, err, codes.DeadlineExceeded, "context deadline exceeded")
}
