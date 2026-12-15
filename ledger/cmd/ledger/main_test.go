package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerclient"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgertest"
)

func TestGRPCAddrFromEnv(t *testing.T) {
	tests := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{}, ":50051"},
		{map[string]string{"LEDGER_GRPC_ADDR": "127.0.0.1:6000"}, "127.0.0.1:6000"},
		{map[string]string{"LEDGER_GRPC_ADDR": ":0"}, ":0"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			assert.Equal(t, tt.want, grpcAddrFromEnv(func(k string) string { return tt.env[k] }))
		})
	}
}

// recorder - зависимости run в памяти: запоминает порядок вызовов и закрытие.
type recorder struct {
	mu         sync.Mutex
	steps      []string
	migrateErr error
	newErr     error
	metrics    http.Handler
	onMetrics  func(net.Addr)
}

func (r *recorder) step(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, s)
}

func (r *recorder) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.steps...)
}

func (r *recorder) deps() deps {
	return deps{
		migrate: func(context.Context) error {
			r.step("migrate")
			return r.migrateErr
		},
		newService: func(context.Context) (service, error) {
			r.step("new")
			if r.newErr != nil {
				return service{}, r.newErr
			}
			return service{
				svc:     ledgertest.NewInMemory(),
				metrics: r.metrics,
				close:   func() error { r.step("close"); return nil },
			}, nil
		},
		readyMetrics: r.onMetrics,
	}
}

// env - окружение для run: LEDGER_GRPC_ADDR задан, метрики отключены (пустой LEDGER_METRICS_ADDR), если не переданы extra.
func env(addr string, extra ...string) func(string) (string, bool) {
	m := map[string]string{"LEDGER_GRPC_ADDR": addr, "LEDGER_METRICS_ADDR": ""}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i]] = extra[i+1]
	}
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestRunServesLedgerAndHealth(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	addrCh := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"-migrate"}, env("127.0.0.1:0"), rec.deps(), func(a net.Addr) { addrCh <- a })
	}()

	var addr net.Addr
	select {
	case addr = <-addrCh:
	case err := <-done:
		t.Fatalf("run завершился до старта: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("сервер не стартовал")
	}

	conn, err := grpc.NewClient(addr.String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	svc := ledgerclient.New(conn)
	require.NoError(t, svc.SetBudget(context.Background(), testUser, ledger.Budget{Category: "еда", Limit: 500}))
	budgets, err := svc.ListBudgets(context.Background(), testUser)
	require.NoError(t, err)
	assert.Equal(t, []ledger.Budget{{UserID: testUser, Category: "еда", Limit: 500}}, budgets)

	hc, err := healthpb.NewHealthClient(conn).Check(context.Background(), &healthpb.HealthCheckRequest{})
	require.NoError(t, err)
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, hc.GetStatus())

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("run не завершился после отмены ctx")
	}
	assert.Equal(t, []string{"migrate", "new", "close"}, rec.got(), "миграции до подключения, соединения закрываются при остановке")
}

func TestRunErrors(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		addr      string
		rec       *recorder
		wantErr   string
		wantSteps []string
	}{
		{"no migrate flag", nil, "bad-address", &recorder{}, "listen", []string{"new", "close"}},
		{"migrate fails", []string{"-migrate"}, "127.0.0.1:0", &recorder{migrateErr: errors.New("db down")}, "db down", []string{"migrate"}},
		{"service fails", nil, "127.0.0.1:0", &recorder{newErr: errors.New("redis down")}, "redis down", []string{"new"}},
		{"bad flag", []string{"-nope"}, "127.0.0.1:0", &recorder{}, "flag provided but not defined", nil},
		{"metrics listen fails", nil, "127.0.0.1:0", &recorder{metrics: http.NotFoundHandler()}, "listen metrics", []string{"new", "close"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := env(tt.addr)
			if tt.name == "metrics listen fails" {
				e = env(tt.addr, "LEDGER_METRICS_ADDR", "bad-address")
			}
			err := run(context.Background(), tt.args, e, tt.rec.deps(), nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Equal(t, tt.wantSteps, tt.rec.got())
		})
	}
}

// testUser - пользователь, от имени которого тесты вызывают сервис.
const testUser int64 = 1

func TestMetricsAddrFromEnv(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"не задана - по умолчанию", map[string]string{}, ":9090"},
		{"задан адрес", map[string]string{"LEDGER_METRICS_ADDR": "127.0.0.1:9191"}, "127.0.0.1:9191"},
		{"пустая строка отключает", map[string]string{"LEDGER_METRICS_ADDR": ""}, ""},
		{"off отключает", map[string]string{"LEDGER_METRICS_ADDR": "OFF"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := metricsAddrFromEnv(func(k string) (string, bool) { v, ok := tt.env[k]; return v, ok })
			assert.Equal(t, tt.want, got)
		})
	}
}

// startRun запускает run в горутине и ждёт адрес gRPC; возвращает канал завершения и отмену.
func startRun(t *testing.T, rec *recorder, e func(string) (string, bool)) (done chan error, cancel context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	addrCh := make(chan net.Addr, 1)
	done = make(chan error, 1)
	go func() { done <- run(ctx, nil, e, rec.deps(), func(a net.Addr) { addrCh <- a }) }()
	select {
	case <-addrCh:
	case err := <-done:
		cancel()
		t.Fatalf("run завершился до старта: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("сервер не стартовал")
	}
	return done, cancel
}

func TestRunServesMetrics(t *testing.T) {
	metricsCh := make(chan net.Addr, 1)
	rec := &recorder{
		metrics: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ledger_cache_reads_total 0\n")
		}),
		onMetrics: func(a net.Addr) { metricsCh <- a },
	}
	done, cancel := startRun(t, rec, env("127.0.0.1:0", "LEDGER_METRICS_ADDR", "127.0.0.1:0"))
	defer cancel()
	maddr := <-metricsCh

	resp, err := http.Get("http://" + maddr.String() + "/metrics")
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, string(body), "ledger_cache_reads_total")

	resp, err = http.Get("http://" + maddr.String() + "/other")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "кроме /metrics сервер ничего не отдаёт")

	cancel()
	require.NoError(t, <-done)
	_, err = http.Get("http://" + maddr.String() + "/metrics")
	assert.Error(t, err, "сервер метрик остановлен вместе с gRPC")
}

func TestRunMetricsDisabled(t *testing.T) {
	called := false
	rec := &recorder{metrics: http.NotFoundHandler(), onMetrics: func(net.Addr) { called = true }}
	done, cancel := startRun(t, rec, env("127.0.0.1:0", "LEDGER_METRICS_ADDR", "off"))
	cancel()
	require.NoError(t, <-done)
	assert.False(t, called, "при off сервер метрик не поднимается")
}

func TestRunLogLevel(t *testing.T) {
	prev := slog.SetLogLoggerLevel(slog.LevelInfo)
	t.Cleanup(func() { slog.SetLogLoggerLevel(prev) })

	err := run(context.Background(), nil, env("127.0.0.1:0", "LOG_LEVEL", "verbose"), (&recorder{}).deps(), nil)
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "LOG_LEVEL"), err.Error())

	rec := &recorder{}
	done, cancel := startRun(t, rec, env("127.0.0.1:0", "LOG_LEVEL", "debug"))
	assert.True(t, slog.Default().Enabled(context.Background(), slog.LevelDebug), "LOG_LEVEL=debug включает Debug")
	cancel()
	require.NoError(t, <-done)
}
