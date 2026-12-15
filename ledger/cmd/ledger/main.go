// Команда ledger - gRPC-сервис Ledger (ledger.v1.LedgerService): бюджеты, транзакции, отчёт, пакетный импорт и CSV.
//
// Сервис собирается фабрикой ledgerapp.Open: PostgreSQL (DATABASE_URL или DB_*) и Redis (REDIS_ADDR, REDIS_DB, REDIS_PASSWORD),
// поэтому логи кеша отчёта (hit/miss на уровне Debug, ошибки на Warn) пишет этот процесс. Адрес gRPC - LEDGER_GRPC_ADDR
// (по умолчанию :50051). Метрики кеша в формате Prometheus отдаёт GET /metrics на LEDGER_METRICS_ADDR (по умолчанию :9090,
// пустая строка или off отключают). Уровень логов - LOG_LEVEL (debug|info|warn|error, по умолчанию info).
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
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/grpcserver"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/loglevel"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerapp"
)

const (
	// DefaultGRPCAddr - адрес gRPC-сервера по умолчанию.
	DefaultGRPCAddr = ":50051"
	// shutdownTimeout - сколько ждать завершения текущих вызовов при остановке.
	shutdownTimeout = 10 * time.Second
	// initTimeout - сколько ждать миграций и подключения к PostgreSQL и Redis при старте.
	initTimeout = 30 * time.Second
	// DefaultMetricsAddr - адрес HTTP-сервера метрик по умолчанию.
	DefaultMetricsAddr = ":9090"
	// metricsHeaderTimeout - ReadHeaderTimeout сервера метрик (защита от медленных клиентов).
	metricsHeaderTimeout = 5 * time.Second
)

// service - то, что run получает от фабрики: сервис, обработчик метрик (nil - метрик нет) и закрытие соединений.
type service struct {
	svc     ledger.Service
	metrics http.Handler
	close   func() error
}

// openService - боевая фабрика: ledgerapp.Open (PostgreSQL, Redis, метрики).
func openService(ctx context.Context) (service, error) {
	a, err := ledgerapp.Open(ctx)
	if err != nil {
		return service{}, err
	}
	return service{svc: a.Service, metrics: a.MetricsHandler, close: a.Close}, nil
}

// deps - внешние зависимости run: в main - настоящие (PostgreSQL и Redis), в тестах - в памяти.
type deps struct {
	migrate    func(ctx context.Context) error
	newService func(ctx context.Context) (service, error)
	// readyMetrics (если не nil) получает адрес сервера метрик после старта; нужен тестам.
	readyMetrics func(net.Addr)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.LookupEnv, deps{migrate: ledgerapp.Migrate, newService: openService}, nil)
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

// metricsAddrFromEnv - адрес сервера метрик из LEDGER_METRICS_ADDR; пустой результат означает "метрики отключены".
// Переменная не задана - DefaultMetricsAddr; пустая строка или off (в любом регистре) - отключено.
func metricsAddrFromEnv(lookup func(string) (string, bool)) string {
	v, ok := lookup("LEDGER_METRICS_ADDR")
	if !ok {
		return DefaultMetricsAddr
	}
	if v = strings.TrimSpace(v); strings.EqualFold(v, "off") {
		return ""
	}
	return v
}

// run запускает сервис и блокируется до отмены ctx. ready (если не nil) получает адрес, на котором слушает сервер.
func run(ctx context.Context, args []string, lookup func(string) (string, bool), d deps, ready func(net.Addr)) error {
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
	getenv := func(k string) string { v, _ := lookup(k); return v }
	if _, err := loglevel.Apply(getenv("LOG_LEVEL")); err != nil {
		return err
	}
	addr := grpcAddrFromEnv(getenv)
	metricsAddr := metricsAddrFromEnv(lookup)

	initCtx, cancelInit := context.WithTimeout(ctx, initTimeout)
	defer cancelInit()
	if *migrate {
		if err := d.migrate(initCtx); err != nil {
			return err
		}
	}
	svc, err := d.newService(initCtx)
	if err != nil {
		return fmt.Errorf("init: %w\ncheck that PostgreSQL and Redis are running, DATABASE_URL / DB_* / REDIS_* are correct and migrations are applied (-migrate)", err)
	}
	cancelInit()
	defer func() {
		if err := svc.close(); err != nil {
			log.Printf("close ledger: %v", err)
		}
	}()

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	defer func() { _ = lis.Close() }() // на случай ошибки старта метрик; после Serve повторное закрытие безвредно

	var metricsSrv *http.Server
	if metricsAddr != "" && svc.metrics != nil {
		mlis, err := net.Listen("tcp", metricsAddr)
		if err != nil {
			return fmt.Errorf("listen metrics %s: %w", metricsAddr, err)
		}
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", svc.metrics)
		metricsSrv = &http.Server{Handler: mux, ReadHeaderTimeout: metricsHeaderTimeout}
		go func() {
			if err := metricsSrv.Serve(mlis); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("metrics server: %v", err)
			}
		}()
		log.Printf("ledger metrics listening on %s (GET /metrics)", mlis.Addr())
		if d.readyMetrics != nil {
			d.readyMetrics(mlis.Addr())
		}
	}

	log.Printf("ledger gRPC listening on %s", lis.Addr())
	if ready != nil {
		ready(lis.Addr())
	}
	err = grpcserver.NewGRPCServer(svc.svc).Serve(ctx, lis, shutdownTimeout)
	if metricsSrv != nil {
		sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if serr := metricsSrv.Shutdown(sctx); serr != nil {
			log.Printf("metrics shutdown: %v", serr)
		}
	}
	return err
}
