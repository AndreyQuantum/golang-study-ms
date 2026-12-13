// Команда gateway - HTTP API (chi) поверх gRPC-сервисов Ledger и Auth.
//
// Gateway не подключается к PostgreSQL и Redis: данные обслуживает ledger (LEDGER_ADDR, ledgerclient.New - тот же
// интерфейс ledger.Service, что и в процессе), регистрацию и вход - auth (AUTH_ADDR). JWT проверяется локально
// общим секретом JWT_SECRET. Соединения gRPC ленивые: gateway стартует и без запущенных сервисов, а запросы к
// недоступному сервису получают 503 (соединение пробуется не дольше секунды, см. dialOptions), а GET /ready проверяет оба сервиса. SIGINT/SIGTERM останавливают HTTP-сервер штатно (Shutdown) и закрывают соединения.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"

	"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1"
	"github.com/AndreyQuantum/golang-study-ms/gateway/internal/api"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerclient"
)

const (
	defaultHTTPAddr   = ":8080"
	defaultLedgerAddr = "localhost:50051"
	defaultAuthAddr   = "localhost:50052"
	// minJWTSecretLen - минимальная длина секрета HS256 в байтах (256 бит), как у auth.
	minJWTSecretLen = 32
)

// config - настройки gateway из окружения.
type config struct {
	HTTPAddr       string
	LedgerAddr     string
	AuthAddr       string
	JWTSecret      []byte
	RequestTimeout time.Duration
}

// configFromEnv читает HTTP_ADDR, LEDGER_ADDR, AUTH_ADDR, JWT_SECRET (обязателен, не короче 32 байт) и REQUEST_TIMEOUT.
func configFromEnv(getenv func(string) string) (config, error) {
	cfg := config{
		HTTPAddr:   valueOr(getenv("HTTP_ADDR"), defaultHTTPAddr),
		LedgerAddr: valueOr(getenv("LEDGER_ADDR"), defaultLedgerAddr),
		AuthAddr:   valueOr(getenv("AUTH_ADDR"), defaultAuthAddr),
	}
	secret := getenv("JWT_SECRET")
	switch {
	case secret == "":
		return config{}, errors.New("JWT_SECRET is required: set the same random string of at least 32 bytes as in auth (openssl rand -hex 32)")
	case len(secret) < minJWTSecretLen:
		return config{}, fmt.Errorf("JWT_SECRET must be at least %d bytes, got %d", minJWTSecretLen, len(secret))
	}
	cfg.JWTSecret = []byte(secret)

	timeout, err := requestTimeoutFromEnv(getenv("REQUEST_TIMEOUT"))
	if err != nil {
		return config{}, err
	}
	cfg.RequestTimeout = timeout
	return cfg, nil
}

// String - конфигурация для лога, без секрета.
func (c config) String() string {
	return fmt.Sprintf("http_addr=%s ledger_addr=%s auth_addr=%s request_timeout=%s jwt_secret=<%d bytes>",
		c.HTTPAddr, c.LedgerAddr, c.AuthAddr, c.RequestTimeout, len(c.JWTSecret))
}

func valueOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// requestTimeoutFromEnv разбирает REQUEST_TIMEOUT (длительность Go: 50ms, 2s, 1m). Пусто - значение по умолчанию.
// Неверное или неположительное значение - ошибка: опечатка не должна молча давать другой таймаут.
func requestTimeoutFromEnv(raw string) (time.Duration, error) {
	if raw == "" {
		return api.DefaultRequestTimeout, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("REQUEST_TIMEOUT=%q: %w (ожидается длительность вроде 500ms или 2s)", raw, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("REQUEST_TIMEOUT=%q: таймаут должен быть больше нуля", raw)
	}
	return d, nil
}

// newHandler открывает (лениво) соединения gRPC с ledger и auth и собирает роутер. closeFn закрывает соединения.
func newHandler(cfg config) (http.Handler, func() error, error) {
	ledgerConn, err := grpc.NewClient(cfg.LedgerAddr, dialOptions()...)
	if err != nil {
		return nil, nil, fmt.Errorf("ledger client %s: %w", cfg.LedgerAddr, err)
	}
	authConn, err := grpc.NewClient(cfg.AuthAddr, dialOptions()...)
	if err != nil {
		_ = ledgerConn.Close()
		return nil, nil, fmt.Errorf("auth client %s: %w", cfg.AuthAddr, err)
	}
	h := api.NewRouter(ledgerclient.New(ledgerConn),
		api.WithTimeout(cfg.RequestTimeout),
		api.WithAuth(authv1.NewAuthServiceClient(authConn), cfg.JWTSecret),
		api.WithReadiness(
			api.ReadinessCheck{Name: "ledger", Check: healthCheck(ledgerConn)},
			api.ReadinessCheck{Name: "auth", Check: healthCheck(authConn)},
		),
	)
	closeFn := func() error { return errors.Join(ledgerConn.Close(), authConn.Close()) }
	return h, closeFn, nil
}

func main() {
	cfg, err := configFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("invalid config: %v", err)
	}
	log.Printf("gateway config: %s", cfg)
	if w := secretWarning(cfg.JWTSecret); w != "" {
		log.Print(w)
	}

	handler, closeFn, err := newHandler(cfg)
	if err != nil {
		log.Fatalf("init: %v", err)
	}
	defer func() {
		if err := closeFn(); err != nil {
			log.Printf("close gRPC connections: %v", err)
		}
	}()
	log.Printf("ledger gRPC: %s, auth gRPC: %s", cfg.LedgerAddr, cfg.AuthAddr)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("gateway listening on %s", srv.Addr)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Printf("server: %v", err)
			_ = closeFn()
			os.Exit(1)
		}
	case <-ctx.Done():
		log.Println("shutting down gateway")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown: %v", err)
		}
		log.Println("gateway stopped")
	}
}
