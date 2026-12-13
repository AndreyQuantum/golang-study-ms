package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/AndreyQuantum/golang-study-ms/auth/token"
	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
)

func TestRequestTimeoutFromEnv(t *testing.T) {
	valid := []struct {
		raw  string
		want time.Duration
	}{
		{"", 2 * time.Second},
		{"2s", 2 * time.Second},
		{"50ms", 50 * time.Millisecond},
		{"1ms", time.Millisecond},
		{"1500ms", 1500 * time.Millisecond},
	}
	for _, tt := range valid {
		t.Run("valid "+tt.raw, func(t *testing.T) {
			got, err := requestTimeoutFromEnv(tt.raw)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	for _, raw := range []string{"abc", "0", "-1s", "10"} {
		t.Run("invalid "+raw, func(t *testing.T) {
			_, err := requestTimeoutFromEnv(raw)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "REQUEST_TIMEOUT")
		})
	}
}

const secret = "0123456789abcdef0123456789abcdef" // 32 байта

func getenv(env map[string]string) func(string) string {
	return func(k string) string { return env[k] }
}

func TestConfigFromEnv(t *testing.T) {
	valid := []struct {
		name string
		env  map[string]string
		want config
	}{
		{"defaults", map[string]string{"JWT_SECRET": secret}, config{
			HTTPAddr: ":8080", LedgerAddr: "localhost:50051", AuthAddr: "localhost:50052",
			JWTSecret: []byte(secret), RequestTimeout: 2 * time.Second,
		}},
		{"all set", map[string]string{
			"JWT_SECRET": secret + "-longer", "HTTP_ADDR": ":9090", "LEDGER_ADDR": "ledger:50051",
			"AUTH_ADDR": "auth:50052", "REQUEST_TIMEOUT": "5s",
		}, config{
			HTTPAddr: ":9090", LedgerAddr: "ledger:50051", AuthAddr: "auth:50052",
			JWTSecret: []byte(secret + "-longer"), RequestTimeout: 5 * time.Second,
		}},
	}
	for _, tt := range valid {
		t.Run(tt.name, func(t *testing.T) {
			got, err := configFromEnv(getenv(tt.env))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	invalid := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"no secret", map[string]string{}, "JWT_SECRET is required"},
		{"short secret", map[string]string{"JWT_SECRET": "short"}, "JWT_SECRET must be at least 32 bytes, got 5"},
		{"31 bytes", map[string]string{"JWT_SECRET": secret[:31]}, "at least 32 bytes"},
		{"bad timeout", map[string]string{"JWT_SECRET": secret, "REQUEST_TIMEOUT": "fast"}, "REQUEST_TIMEOUT"},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			_, err := configFromEnv(getenv(tt.env))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestConfigStringHidesSecret(t *testing.T) {
	cfg, err := configFromEnv(getenv(map[string]string{"JWT_SECRET": secret}))
	require.NoError(t, err)
	s := cfg.String()
	assert.NotContains(t, s, secret)
	for _, want := range []string{":8080", "localhost:50051", "localhost:50052", "2s", "<32 bytes>"} {
		assert.Contains(t, s, want)
	}
}

// fakeLedger - сервер ledger.v1 с одним бюджетом: проверяет, что gateway ходит в ledger по gRPC.
type fakeLedger struct {
	ledgerv1.UnimplementedLedgerServiceServer
}

func (fakeLedger) ListBudgets(context.Context, *ledgerv1.ListBudgetsRequest) (*ledgerv1.ListBudgetsResponse, error) {
	return &ledgerv1.ListBudgetsResponse{Budgets: []*ledgerv1.Budget{{Category: "еда", Limit: 500}}}, nil
}

func startFakeLedger(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	ledgerv1.RegisterLedgerServiceServer(srv, fakeLedger{})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func closedAddr(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := lis.Addr().String()
	require.NoError(t, lis.Close())
	return addr
}

func bearer(t *testing.T) string {
	t.Helper()
	iss, err := token.NewIssuer([]byte(secret), time.Hour)
	require.NoError(t, err)
	raw, _, err := iss.Issue(1, "a@b.c")
	require.NoError(t, err)
	return "Bearer " + raw
}

func TestNewHandler(t *testing.T) {
	tests := []struct {
		name       string
		ledgerAddr func(t *testing.T) string
		path       string
		auth       bool
		wantCode   int
		wantBody   string
	}{
		{"ping", closedAddr, "/ping", false, http.StatusOK, `{"message":"pong"}`},
		{"no token", startFakeLedger, "/api/budgets", false, http.StatusUnauthorized, `{"error":"missing or invalid token"}`},
		{"budgets from ledger over gRPC", startFakeLedger, "/api/budgets", true, http.StatusOK, `[{"category":"еда","limit":500}]`},
		{"ledger down", closedAddr, "/api/budgets", true, http.StatusServiceUnavailable, `{"error":"ledger service unavailable"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{HTTPAddr: ":0", LedgerAddr: tt.ledgerAddr(t), AuthAddr: closedAddr(t),
				JWTSecret: []byte(secret), RequestTimeout: 2 * time.Second}
			h, closeFn, err := newHandler(cfg)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, closeFn()) })

			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			if tt.auth {
				req.Header.Set("Authorization", bearer(t))
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, tt.wantCode, rec.Code, rec.Body.String())
			assert.JSONEq(t, tt.wantBody, strings.TrimSpace(rec.Body.String()))
		})
	}
}

func TestAuthDownIsServiceUnavailable(t *testing.T) {
	cfg := config{HTTPAddr: ":0", LedgerAddr: closedAddr(t), AuthAddr: closedAddr(t), JWTSecret: []byte(secret), RequestTimeout: 2 * time.Second}
	h, closeFn, err := newHandler(cfg)
	require.NoError(t, err)
	defer func() { _ = closeFn() }()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"email":"a@b.c","password":"secret123"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.JSONEq(t, `{"error":"auth service unavailable"}`, rec.Body.String())
}
