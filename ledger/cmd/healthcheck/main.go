// Команда healthcheck - проверка gRPC-сервиса по протоколу grpc.health.v1 для healthcheck контейнеров ledger и auth
// (вместо внешнего grpc_health_probe). Код выхода 0 - сервис отвечает SERVING, 1 - нет, 2 - неверные флаги.
//
//	healthcheck -addr localhost:50051            # весь сервер
//	healthcheck -addr localhost:50052 -service auth.v1.AuthService
//
// Пакет не импортирует ничего из ledger, кроме зависимостей gRPC, поэтому собирается и в образе auth.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "localhost:50051", "gRPC server address host:port")
	service := fs.String("service", "", "service name for grpc.health.v1 (empty - the whole server)")
	timeout := fs.Duration("timeout", 3*time.Second, "check timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	if err := check(ctx, *addr, *service); err != nil {
		_, _ = fmt.Fprintf(stderr, "unhealthy: %v\n", err)
		return 1
	}
	return 0
}

// check возвращает nil, если сервер addr отвечает SERVING для service.
func check(ctx context.Context, addr, service string) error {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("connect %s: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()

	resp, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{Service: service}, grpc.WaitForReady(true))
	if err != nil {
		return fmt.Errorf("health check %s: %w", addr, err)
	}
	if st := resp.GetStatus(); st != healthpb.HealthCheckResponse_SERVING {
		return fmt.Errorf("%s: status %s", addr, st)
	}
	return nil
}
