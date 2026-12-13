package main

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
)

const (
	// maxRecvMsgSize - предел ответа сервиса: по умолчанию клиент gRPC читает до 4 MiB, а выгрузка CSV или большой
	// отчёт бывают крупнее. Серверу ledger разрешено слать до 64 MiB (grpcserver.MaxSendMsgSize).
	maxRecvMsgSize = 64 << 20

	// minConnectTimeout - сколько ждать установки одного соединения. По умолчанию gRPC ждёт 20 секунд: пока ledger
	// остановлен, а адрес не отвечает, запросы без WaitForReady висят всё это время и заканчиваются 504. Короткий
	// срок переводит канал в TRANSIENT_FAILURE за секунду, и запросы сразу получают Unavailable (503).
	minConnectTimeout = time.Second

	// keepaliveTime и keepaliveTimeout - пинги по простаивающему соединению (gRPC не разрешает период меньше 10 секунд):
	// остановленный без FIN сервис обнаруживается за ~12 секунд, а не через таймаут TCP.
	keepaliveTime    = 10 * time.Second
	keepaliveTimeout = 2 * time.Second
)

// dialOptions - настройки клиентских соединений gateway с ledger и auth: без TLS (внутренняя сеть compose),
// лимит ответа, быстрое переподключение и keepalive. Серверы разрешают такие пинги (KeepaliveEnforcementPolicy).
func dialOptions() []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxRecvMsgSize)),
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff: backoff.Config{
				BaseDelay:  100 * time.Millisecond,
				Multiplier: 1.6,
				Jitter:     0.2,
				MaxDelay:   time.Second,
			},
			MinConnectTimeout: minConnectTimeout,
		}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                keepaliveTime,
			Timeout:             keepaliveTimeout,
			PermitWithoutStream: true,
		}),
	}
}

// healthCheck возвращает проверку готовности сервиса за conn по протоколу grpc.health.v1 (весь сервер).
func healthCheck(conn grpc.ClientConnInterface) func(ctx context.Context) error {
	hc := healthpb.NewHealthClient(conn)
	return func(ctx context.Context) error {
		resp, err := hc.Check(ctx, &healthpb.HealthCheckRequest{})
		if err != nil {
			return err
		}
		if resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
			return fmt.Errorf("health status %s", resp.GetStatus())
		}
		return nil
	}
}

// jwtSecretPlaceholder - значение JWT_SECRET из .env.example. Стенд с ним запускается (cp .env.example .env), но
// токены может подделать любой, кто видел репозиторий, поэтому при старте сервисы пишут предупреждение.
const jwtSecretPlaceholder = "change-me-to-a-random-string-of-32-plus-bytes"

// secretWarning - предупреждение для лога, если секрет JWT совпадает с плейсхолдером из .env.example; иначе "".
func secretWarning(secret []byte) string {
	if string(secret) != jwtSecretPlaceholder {
		return ""
	}
	return "WARNING: JWT_SECRET is the placeholder from .env.example - anyone can forge tokens. " +
		"Set a random value in .env (openssl rand -hex 32), the same for auth and gateway."
}
