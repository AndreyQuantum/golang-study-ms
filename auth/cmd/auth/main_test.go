package main

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1"
	"github.com/AndreyQuantum/golang-study-ms/auth/internal/testdb"
	"github.com/AndreyQuantum/golang-study-ms/auth/token"
)

func TestMain(m *testing.M) { testdb.Main(m) }

const secret = "0123456789abcdef0123456789abcdef"

func TestRunConfigErrors(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		wantErr string
	}{
		{"unknown flag", []string{"-nope"}, map[string]string{"JWT_SECRET": secret}, "flag provided but not defined"},
		{"no secret", nil, map[string]string{"JWT_SECRET": ""}, "JWT_SECRET is required"},
		{"short secret", nil, map[string]string{"JWT_SECRET": "short"}, "JWT_SECRET must be at least 32 bytes"},
		{"bad ttl", nil, map[string]string{"JWT_SECRET": secret, "JWT_TTL": "soon"}, "JWT_TTL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("JWT_TTL", "")
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			err := run(context.Background(), tt.args, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestRunServesUntilCanceled(t *testing.T) {
	testdb.Open(t) // пропуск без AUTH_TEST_DATABASE_URL и пустая таблица users
	t.Setenv("DATABASE_URL", testdb.DSN(t))
	t.Setenv("JWT_SECRET", secret)
	t.Setenv("JWT_TTL", "1h")
	t.Setenv("AUTH_GRPC_ADDR", "127.0.0.1:0")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrCh := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"-migrate"}, func(a net.Addr) { addrCh <- a }) }()

	var addr net.Addr
	select {
	case addr = <-addrCh:
	case err := <-done:
		t.Fatalf("run завершился раньше времени: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("сервер не стартовал")
	}

	conn, err := grpc.NewClient(addr.String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	client := authv1.NewAuthServiceClient(conn)

	reg, err := client.Register(ctx, &authv1.RegisterRequest{Email: "a@b.c", Password: "secret123"})
	require.NoError(t, err)
	login, err := client.Login(ctx, &authv1.LoginRequest{Email: "a@b.c", Password: "secret123"})
	require.NoError(t, err)
	assert.Equal(t, int64(3600), login.GetExpiresIn())
	claims, err := token.Verify([]byte(secret), login.GetAccessToken(), time.Now())
	require.NoError(t, err)
	assert.Equal(t, reg.GetUserId(), claims.UserID)

	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("run не остановился после отмены")
	}
}
