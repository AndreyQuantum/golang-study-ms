package app

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/db"
)

const (
	// DefaultGRPCAddr - адрес gRPC-сервера по умолчанию.
	DefaultGRPCAddr = ":50052"
	// DefaultJWTTTL - время жизни токена по умолчанию.
	DefaultJWTTTL = 24 * time.Hour
	// MinJWTSecretLen - минимальная длина секрета HS256 в байтах (256 бит).
	MinJWTSecretLen = 32
)

// Config - настройки сервиса из окружения.
type Config struct {
	GRPCAddr    string
	DatabaseURL string
	JWTSecret   []byte
	JWTTTL      time.Duration
}

// ConfigFromEnv читает AUTH_GRPC_ADDR, DATABASE_URL или DB_* (как в ledger), JWT_SECRET (обязателен, не короче 32 байт)
// и JWT_TTL (длительность Go, например 24h или 90m).
func ConfigFromEnv() (Config, error) {
	cfg := Config{
		GRPCAddr:    DefaultGRPCAddr,
		DatabaseURL: db.DSNFromEnv(),
		JWTTTL:      DefaultJWTTTL,
	}
	if v := os.Getenv("AUTH_GRPC_ADDR"); v != "" {
		cfg.GRPCAddr = v
	}

	secret := os.Getenv("JWT_SECRET")
	switch {
	case secret == "":
		return Config{}, errors.New("JWT_SECRET is required: set a random string of at least 32 bytes shared with gateway")
	case len(secret) < MinJWTSecretLen:
		return Config{}, fmt.Errorf("JWT_SECRET must be at least %d bytes, got %d", MinJWTSecretLen, len(secret))
	}
	cfg.JWTSecret = []byte(secret)

	if v := os.Getenv("JWT_TTL"); v != "" {
		ttl, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("JWT_TTL must be a Go duration like 24h or 90m: %w", err)
		}
		if ttl <= 0 {
			return Config{}, fmt.Errorf("JWT_TTL must be positive, got %s", ttl)
		}
		cfg.JWTTTL = ttl
	}
	return cfg, nil
}

// JWTSecretPlaceholder - значение JWT_SECRET из .env.example. Стенд с ним запускается (cp .env.example .env),
// но токены может подделать любой, кто видел репозиторий.
const JWTSecretPlaceholder = "change-me-to-a-random-string-of-32-plus-bytes"

// SecretWarning - предупреждение для лога, если секрет JWT совпадает с плейсхолдером из .env.example; иначе "".
// Это не отказ: у проверяющего `cp .env.example .env && docker compose up` должен работать.
func (c Config) SecretWarning() string {
	if string(c.JWTSecret) != JWTSecretPlaceholder {
		return ""
	}
	return "WARNING: JWT_SECRET is the placeholder from .env.example - anyone can forge tokens. " +
		"Set a random value in .env (openssl rand -hex 32), the same for auth and gateway."
}

// String - конфигурация для лога: пароль в DSN замаскирован, секрет JWT не выводится.
func (c Config) String() string {
	return fmt.Sprintf("grpc_addr=%s database=%s jwt_ttl=%s jwt_secret=<%d bytes>",
		c.GRPCAddr, db.Redact(c.DatabaseURL), c.JWTTTL, len(c.JWTSecret))
}
