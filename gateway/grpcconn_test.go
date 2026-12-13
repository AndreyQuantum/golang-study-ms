package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
)

// healthServer поднимает gRPC-сервер только с health-сервисом (статус SERVING у всего сервера).
func healthServer(t *testing.T, status healthpb.HealthCheckResponse_ServingStatus) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	hs := health.NewServer()
	hs.SetServingStatus("", status)
	healthpb.RegisterHealthServer(srv, hs)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func serveReady(t *testing.T, cfg config) (int, string) {
	t.Helper()
	h, closeFn, err := newHandler(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func TestReadyEndpoint(t *testing.T) {
	serving := healthpb.HealthCheckResponse_SERVING
	notServing := healthpb.HealthCheckResponse_NOT_SERVING
	tests := []struct {
		name         string
		ledger, auth func(t *testing.T) string
		wantCode     int
		wantBody     string
	}{
		{"both serving", func(t *testing.T) string { return healthServer(t, serving) }, func(t *testing.T) string { return healthServer(t, serving) },
			http.StatusOK, `{"status":"ready"}`},
		{"ledger down", closedAddr, func(t *testing.T) string { return healthServer(t, serving) },
			http.StatusServiceUnavailable, `{"error":"ledger not ready"}`},
		{"auth down", func(t *testing.T) string { return healthServer(t, serving) }, closedAddr,
			http.StatusServiceUnavailable, `{"error":"auth not ready"}`},
		{"auth not serving", func(t *testing.T) string { return healthServer(t, serving) }, func(t *testing.T) string { return healthServer(t, notServing) },
			http.StatusServiceUnavailable, `{"error":"auth not ready"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{HTTPAddr: ":0", LedgerAddr: tt.ledger(t), AuthAddr: tt.auth(t), JWTSecret: []byte(secret), RequestTimeout: 2 * time.Second}
			start := time.Now()
			code, body := serveReady(t, cfg)
			assert.Equal(t, tt.wantCode, code, body)
			assert.JSONEq(t, tt.wantBody, body)
			assert.Less(t, time.Since(start), 2*time.Second)
		})
	}
}

// bigLedger отдаёт выгрузку CSV заданного размера.
type bigLedger struct {
	ledgerv1.UnimplementedLedgerServiceServer
	size int
}

func (b bigLedger) ExportTransactionsCSV(context.Context, *ledgerv1.ExportTransactionsCSVRequest) (*ledgerv1.ExportTransactionsCSVResponse, error) {
	return &ledgerv1.ExportTransactionsCSVResponse{Data: make([]byte, b.size)}, nil
}

func startBigLedger(t *testing.T, size int) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.MaxSendMsgSize(size + 1024))
	ledgerv1.RegisterLedgerServiceServer(srv, bigLedger{size: size})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func exportCSV(t *testing.T, ledgerAddr string) *httptest.ResponseRecorder {
	t.Helper()
	cfg := config{HTTPAddr: ":0", LedgerAddr: ledgerAddr, AuthAddr: closedAddr(t), JWTSecret: []byte(secret), RequestTimeout: 10 * time.Second}
	h, closeFn, err := newHandler(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	req := httptest.NewRequest(http.MethodGet, "/api/transactions/export.csv", nil)
	req.Header.Set("Authorization", bearer(t))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Ответ ledger больше 4 MiB (лимита gRPC по умолчанию) проходит: клиент gateway читает до maxRecvMsgSize.
func TestLargeResponseWithinLimit(t *testing.T) {
	rec := exportCSV(t, startBigLedger(t, 6<<20))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, 6<<20, rec.Body.Len())
}

// Ответ больше maxRecvMsgSize - 500 с понятным текстом, а не generic internal server error.
func TestResponseOverLimitIsReadable(t *testing.T) {
	rec := exportCSV(t, startBigLedger(t, maxRecvMsgSize+1024))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.JSONEq(t, `{"error":"ledger message too large"}`, rec.Body.String())
}

// silentListener принимает TCP-соединения и ничего не отвечает (не говорит по HTTP/2): ledger "завис".
func silentListener(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var conns []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := lis.Accept()
			if err != nil {
				return
			}
			conns = append(conns, c)
		}
	}()
	t.Cleanup(func() {
		_ = lis.Close()
		<-done
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return lis.Addr().String()
}

// Ledger принимает TCP, но не отвечает: первый запрос получает 503 быстрее REQUEST_TIMEOUT (MinConnectTimeout),
// следующие и /ready - сразу. Без WithConnectParams первый запрос висел бы 20 секунд и закончился 504.
func TestSilentLedgerFastUnavailable(t *testing.T) {
	cfg := config{HTTPAddr: ":0", LedgerAddr: silentListener(t), AuthAddr: closedAddr(t), JWTSecret: []byte(secret), RequestTimeout: 5 * time.Second}
	h, closeFn, err := newHandler(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })

	get := func(path string) (*httptest.ResponseRecorder, time.Duration) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", bearer(t))
		rec := httptest.NewRecorder()
		start := time.Now()
		h.ServeHTTP(rec, req)
		return rec, time.Since(start)
	}

	rec, d := get("/api/budgets")
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"ledger service unavailable"}`, rec.Body.String())
	assert.Less(t, d, 3*time.Second)

	rec, d = get("/api/budgets")
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Less(t, d, 100*time.Millisecond)

	rec, d = get("/ready")
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.JSONEq(t, `{"error":"ledger not ready"}`, rec.Body.String())
	assert.Less(t, d, 100*time.Millisecond)
}

func TestDialOptionsSet(t *testing.T) {
	assert.Equal(t, 64<<20, maxRecvMsgSize)
	assert.LessOrEqual(t, minConnectTimeout, 2*time.Second, "быстрый отказ при недоступном сервисе")
	assert.GreaterOrEqual(t, keepaliveTime, 10*time.Second, "gRPC не разрешает период keepalive меньше 10 секунд")
}

func TestSecretWarning(t *testing.T) {
	t.Run("placeholder", func(t *testing.T) {
		w := secretWarning([]byte(jwtSecretPlaceholder))
		assert.Contains(t, w, "WARNING")
		assert.Contains(t, w, "JWT_SECRET")
	})
	t.Run("custom", func(t *testing.T) {
		assert.Empty(t, secretWarning([]byte(secret)))
	})
	// плейсхолдер в коде совпадает с .env.example, иначе предупреждение не сработает на cp .env.example .env
	t.Run("matches .env.example", func(t *testing.T) {
		data, err := os.ReadFile("../.env.example")
		require.NoError(t, err)
		assert.Contains(t, string(data), "JWT_SECRET="+jwtSecretPlaceholder)
	})
	// конфигурация с плейсхолдером допустима (стенд поднимается), предупреждение только в логе
	t.Run("config accepts placeholder", func(t *testing.T) {
		cfg, err := configFromEnv(getenv(map[string]string{"JWT_SECRET": jwtSecretPlaceholder}))
		require.NoError(t, err)
		assert.NotEmpty(t, secretWarning(cfg.JWTSecret))
	})
}
