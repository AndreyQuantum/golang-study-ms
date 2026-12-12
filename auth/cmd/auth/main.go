// Команда auth - gRPC-сервис Auth (auth.v1.AuthService): регистрация, вход по email и паролю, выдача и проверка JWT.
//
// Настройки - из окружения (AUTH_GRPC_ADDR, DATABASE_URL или DB_*, JWT_SECRET, JWT_TTL), флаг -migrate применяет
// встроенные миграции перед стартом. SIGINT/SIGTERM останавливают сервер штатно (GracefulStop с таймаутом, затем Stop).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/app"
)

// shutdownTimeout - сколько ждать завершения текущих вызовов при остановке.
const shutdownTimeout = 10 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], nil)
	stop()
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		log.Fatalf("auth: %v", err)
	}
	log.Println("auth stopped")
}

// run запускает сервис и блокируется до отмены ctx. ready (если не nil) получает адрес, на котором слушает сервер.
func run(ctx context.Context, args []string, ready func(net.Addr)) error {
	fs := flag.NewFlagSet("auth", flag.ContinueOnError)
	migrate := fs.Bool("migrate", false, "apply embedded database migrations before start")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stderr)
			fs.PrintDefaults()
		}
		return err
	}

	cfg, err := app.ConfigFromEnv()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log.Printf("auth config: %s", cfg)
	if w := cfg.SecretWarning(); w != "" {
		log.Print(w)
	}

	pool, err := app.OpenDB(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = pool.Close() }()

	if *migrate {
		if err := app.Migrate(ctx, pool); err != nil {
			return err
		}
	}

	svc, err := app.NewService(pool, cfg)
	if err != nil {
		return err
	}
	lis, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.GRPCAddr, err)
	}
	log.Printf("auth gRPC listening on %s", lis.Addr())
	if ready != nil {
		ready(lis.Addr())
	}
	return app.NewGRPCServer(svc).Serve(ctx, lis, shutdownTimeout)
}
