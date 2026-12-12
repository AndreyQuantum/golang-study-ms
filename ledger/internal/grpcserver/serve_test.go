package grpcserver

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
)

func TestGRPCServerRegistersServices(t *testing.T) {
	s := NewGRPCServer(newMemoryService())
	info := s.srv.GetServiceInfo()
	for _, name := range []string{
		ledgerv1.LedgerService_ServiceDesc.ServiceName,
		healthpb.Health_ServiceDesc.ServiceName,
		"grpc.reflection.v1.ServerReflection",
	} {
		assert.Contains(t, info, name)
	}
}

func TestServeHealthAndGracefulStop(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := NewGRPCServer(newMemoryService())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, lis, time.Second) }()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	hc := healthpb.NewHealthClient(conn)

	tests := []struct {
		service string
		want    healthpb.HealthCheckResponse_ServingStatus
	}{
		{"", healthpb.HealthCheckResponse_SERVING},
		{ledgerv1.LedgerService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING},
	}
	for _, tt := range tests {
		t.Run("health "+tt.service, func(t *testing.T) {
			resp, err := hc.Check(context.Background(), &healthpb.HealthCheckRequest{Service: tt.service})
			require.NoError(t, err)
			assert.Equal(t, tt.want, resp.GetStatus())
		})
	}

	// сервис ledger отвечает через тот же сервер
	_, err = ledgerv1.NewLedgerServiceClient(conn).ListBudgets(context.Background(), &ledgerv1.ListBudgetsRequest{UserId: 1})
	require.NoError(t, err)

	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err, "штатная остановка - без ошибки")
	case <-time.After(5 * time.Second):
		t.Fatal("Serve не завершился после отмены ctx")
	}
}

func TestServeReturnsListenerError(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, lis.Close())
	err = NewGRPCServer(newMemoryService()).Serve(context.Background(), lis, time.Second)
	assert.Error(t, err)
}

// TestServeMessageLimits: запрос больше MaxRecvMsgSize отклоняется с RESOURCE_EXHAUSTED, запрос в пределах лимита
// (больше прежних 4 MiB) принимается.
func TestServeMessageLimits(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := NewGRPCServer(newMemoryService())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, lis, time.Second) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	c := ledgerv1.NewLedgerServiceClient(conn)

	// 6 MiB: больше лимита gRPC по умолчанию (4 MiB), но в пределах MaxRecvMsgSize; CSV без строк-данных - ответ с ошибками
	// валидации, главное, что сервер дошёл до обработчика, а не отказал по размеру.
	_, err = c.ImportTransactionsCSV(context.Background(), &ledgerv1.ImportTransactionsCSVRequest{UserId: 1, Data: make([]byte, 6<<20)})
	assert.NotEqual(t, codes.ResourceExhausted, status.Code(err), "6 MiB должны приниматься")

	_, err = c.ImportTransactionsCSV(context.Background(), &ledgerv1.ImportTransactionsCSVRequest{UserId: 1, Data: make([]byte, MaxRecvMsgSize+1)})
	assert.Equal(t, codes.ResourceExhausted, status.Code(err), "больше MaxRecvMsgSize - RESOURCE_EXHAUSTED")
}
