package grpcserver

import (
	"context"
	"errors"
	"net"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"

	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
)

// GRPCServer - gRPC-сервер с LedgerService, health-сервисом (grpc.health.v1) и reflection (для grpcurl).
type GRPCServer struct {
	srv    *grpc.Server
	health *health.Server
}

// Лимиты сообщений gRPC. По умолчанию сервер принимает до 4 MiB, что мало для выгрузки CSV и больших отчётов;
// запросы приходят от gateway с телом до 1 MiB, поэтому приёму хватает 16 MiB, а ответу разрешено до 64 MiB
// (клиент gateway читает ответы тоже до 64 MiB).
const (
	MaxRecvMsgSize = 16 << 20
	MaxSendMsgSize = 64 << 20
)

// serverOptions - настройки grpc.Server: перехват паники (recoveryInterceptor первым в цепочке), лимиты сообщений
// и политика keepalive. Клиент gateway шлёт keepalive-пинги раз в 10 секунд даже без активных вызовов, поэтому
// серверу нужна политика, которая их разрешает (по умолчанию слишком частые пинги закрывают соединение
// с too_many_pings).
func serverOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(recoveryInterceptor),
		grpc.MaxRecvMsgSize(MaxRecvMsgSize),
		grpc.MaxSendMsgSize(MaxSendMsgSize),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 5 * time.Second, PermitWithoutStream: true}),
	}
}

func NewGRPCServer(svc service.Service) *GRPCServer {
	srv := grpc.NewServer(serverOptions()...)
	ledgerv1.RegisterLedgerServiceServer(srv, New(svc))

	hs := health.NewServer()
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	hs.SetServingStatus(ledgerv1.LedgerService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(srv, hs)

	reflection.Register(srv)
	return &GRPCServer{srv: srv, health: hs}
}

// Serve обслуживает lis, пока не отменён ctx. После отмены health переходит в NOT_SERVING,
// GracefulStop дожидается текущих вызовов, а если они не уложились в shutdownTimeout - Stop обрывает их.
// Возвращает nil при штатной остановке и ошибку, если сервер упал сам.
func (s *GRPCServer) Serve(ctx context.Context, lis net.Listener, shutdownTimeout time.Duration) error {
	serveErr := make(chan error, 1)
	go func() { serveErr <- s.srv.Serve(lis) }()

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}

	s.health.Shutdown()
	stopped := make(chan struct{})
	go func() {
		s.srv.GracefulStop()
		close(stopped)
	}()
	timer := time.NewTimer(shutdownTimeout)
	defer timer.Stop()
	select {
	case <-stopped:
	case <-timer.C:
		s.srv.Stop()
		<-stopped
	}

	if err := <-serveErr; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}
