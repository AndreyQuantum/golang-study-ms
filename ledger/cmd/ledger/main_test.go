package main

import (
	"context"
	"errors"
	"net"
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
		newService: func(context.Context) (ledger.Service, func() error, error) {
			r.step("new")
			if r.newErr != nil {
				return nil, nil, r.newErr
			}
			return ledgertest.NewInMemory(), func() error { r.step("close"); return nil }, nil
		},
	}
}

func env(addr string) func(string) string {
	return func(k string) string {
		if k == "LEDGER_GRPC_ADDR" {
			return addr
		}
		return ""
	}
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := run(context.Background(), tt.args, env(tt.addr), tt.rec.deps(), nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Equal(t, tt.wantSteps, tt.rec.got())
		})
	}
}

// testUser - пользователь, от имени которого тесты вызывают сервис.
const testUser int64 = 1
