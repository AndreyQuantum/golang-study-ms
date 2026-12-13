// Команда ledger - gRPC-сервис Ledger (ledger.v1.LedgerService): бюджеты, транзакции, отчёт, пакетный импорт и CSV.
//
// Сервис собирается фабрикой ledgerapp.New: PostgreSQL (DATABASE_URL или DB_*) и Redis (REDIS_ADDR, REDIS_DB, REDIS_PASSWORD),
// поэтому логи кеша отчёта (cache hit / cache miss) пишет этот процесс. Адрес gRPC - LEDGER_GRPC_ADDR (по умолчанию :50051).
// Флаг -migrate применяет встроенные миграции (ledgerapp.Migrate) перед стартом. Кроме LedgerService сервер отдаёт
// grpc.health.v1 (SERVING) и reflection (для grpcurl). SIGINT/SIGTERM останавливают сервер штатно: health переходит
// в NOT_SERVING, текущие вызовы дорабатывают (GracefulStop, не дольше shutdownTimeout), соединения закрываются.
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

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/grpcserver"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerapp"
)

const (
	// DefaultGRPCAddr - адрес gRPC-сервера по умолчанию.
	DefaultGRPCAddr = ":50051"
	// shutdownTimeout - сколько ждать завершения текущих вызовов при остановке.
	shutdownTimeout = 10 * time.Second
	// initTimeout - сколько ждать миграций и подключения к PostgreSQL и Redis при старте.
	initTimeout = 30 * time.Second
)

// deps - внешние зависимости run: в main - настоящие (PostgreSQL и Redis), в тестах - в памяти.
type deps struct {
	migrate    func(ctx context.Context) error
	newService func(ctx context.Context) (ledger.Service, func() error, error)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Getenv, deps{migrate: ledgerapp.Migrate, newService: ledgerapp.New}, nil)
	stop()
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		log.Fatalf("ledger: %v", err)
	}
	log.Println("ledger stopped")
}

// grpcAddrFromEnv - адрес gRPC-сервера из LEDGER_GRPC_ADDR.
func grpcAddrFromEnv(getenv func(string) string) string {
	if v := getenv("LEDGER_GRPC_ADDR"); v != "" {
		return v
	}
	return DefaultGRPCAddr
}

// run запускает сервис и блокируется до отмены ctx. ready (если не nil) получает адрес, на котором слушает сервер.
func run(ctx context.Context, args []string, getenv func(string) string, d deps, ready func(net.Addr)) error {
	fs := flag.NewFlagSet("ledger", flag.ContinueOnError)
	migrate := fs.Bool("migrate", false, "apply embedded database migrations before start")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stderr)
			fs.PrintDefaults()
		}
		return err
	}
	addr := grpcAddrFromEnv(getenv)

	initCtx, cancelInit := context.WithTimeout(ctx, initTimeout)
	defer cancelInit()
	if *migrate {
		if err := d.migrate(initCtx); err != nil {
			return err
		}
	}
	svc, closeFn, err := d.newService(initCtx)
	if err != nil {
		return fmt.Errorf("init: %w\ncheck that PostgreSQL and Redis are running, DATABASE_URL / DB_* / REDIS_* are correct and migrations are applied (-migrate)", err)
	}
	cancelInit()
	defer func() {
		if err := closeFn(); err != nil {
			log.Printf("close ledger: %v", err)
		}
	}()

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	log.Printf("ledger gRPC listening on %s", lis.Addr())
	if ready != nil {
		ready(lis.Addr())
	}
	return grpcserver.NewGRPCServer(svc).Serve(ctx, lis, shutdownTimeout)
}
