package app

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const goodSecret = "0123456789abcdef0123456789abcdef" // 32 байта

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"AUTH_GRPC_ADDR", "DATABASE_URL", "DB_HOST", "DB_PORT", "DB_USER", "DB_PASS", "DB_NAME", "JWT_SECRET", "JWT_TTL"} {
		t.Setenv(k, "")
	}
}

func TestConfigFromEnv(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    Config
		wantErr string
	}{
		{
			name: "defaults",
			env:  map[string]string{"JWT_SECRET": goodSecret},
			want: Config{
				GRPCAddr:    ":50052",
				DatabaseURL: "postgres://postgres:postgres@localhost:5432/cashapp?sslmode=disable",
				JWTSecret:   []byte(goodSecret),
				JWTTTL:      24 * time.Hour,
			},
		},
		{
			name: "custom",
			env: map[string]string{
				"JWT_SECRET":     goodSecret + "-longer",
				"AUTH_GRPC_ADDR": "127.0.0.1:6000",
				"DATABASE_URL":   "postgres://u:p@db:5432/x?sslmode=disable",
				"DB_HOST":        "ignored",
				"JWT_TTL":        "1h30m",
			},
			want: Config{
				GRPCAddr:    "127.0.0.1:6000",
				DatabaseURL: "postgres://u:p@db:5432/x?sslmode=disable",
				JWTSecret:   []byte(goodSecret + "-longer"),
				JWTTTL:      90 * time.Minute,
			},
		},
		{
			name: "db parts",
			env:  map[string]string{"JWT_SECRET": goodSecret, "DB_HOST": "db", "DB_NAME": "cashapp2"},
			want: Config{
				GRPCAddr:    ":50052",
				DatabaseURL: "postgres://postgres:postgres@db:5432/cashapp2?sslmode=disable",
				JWTSecret:   []byte(goodSecret),
				JWTTTL:      24 * time.Hour,
			},
		},
		{name: "no secret", env: map[string]string{}, wantErr: "JWT_SECRET is required"},
		{name: "short secret", env: map[string]string{"JWT_SECRET": goodSecret[:31]}, wantErr: "JWT_SECRET must be at least 32 bytes, got 31"},
		{name: "bad ttl", env: map[string]string{"JWT_SECRET": goodSecret, "JWT_TTL": "day"}, wantErr: "JWT_TTL"},
		{name: "ttl without unit", env: map[string]string{"JWT_SECRET": goodSecret, "JWT_TTL": "3600"}, wantErr: "JWT_TTL"},
		{name: "zero ttl", env: map[string]string{"JWT_SECRET": goodSecret, "JWT_TTL": "0s"}, wantErr: "JWT_TTL must be positive"},
		{name: "negative ttl", env: map[string]string{"JWT_SECRET": goodSecret, "JWT_TTL": "-1h"}, wantErr: "JWT_TTL must be positive"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			got, err := ConfigFromEnv()
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.NotContains(t, err.Error(), goodSecret[:31], "секрет не попадает в текст ошибки")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestConfigStringHidesSecrets(t *testing.T) {
	cfg := Config{GRPCAddr: ":50052", DatabaseURL: "postgres://u:dbpass@h/d", JWTSecret: []byte(goodSecret), JWTTTL: time.Hour}
	s := cfg.String()
	assert.NotContains(t, s, goodSecret)
	assert.NotContains(t, s, "dbpass")
	assert.True(t, strings.Contains(s, ":50052") && strings.Contains(s, "1h0m0s"), s)
}

func TestSecretWarning(t *testing.T) {
	t.Run("placeholder", func(t *testing.T) {
		w := Config{JWTSecret: []byte(JWTSecretPlaceholder)}.SecretWarning()
		assert.Contains(t, w, "WARNING")
		assert.Contains(t, w, "JWT_SECRET")
	})
	t.Run("custom", func(t *testing.T) {
		assert.Empty(t, Config{JWTSecret: []byte("0123456789abcdef0123456789abcdef")}.SecretWarning())
	})
	// плейсхолдер в коде совпадает с .env.example, а конфигурация с ним допустима
	t.Run("matches .env.example and is accepted", func(t *testing.T) {
		data, err := os.ReadFile("../../../.env.example")
		require.NoError(t, err)
		assert.Contains(t, string(data), "JWT_SECRET="+JWTSecretPlaceholder)

		t.Setenv("JWT_SECRET", JWTSecretPlaceholder)
		cfg, err := ConfigFromEnv()
		require.NoError(t, err)
		assert.NotEmpty(t, cfg.SecretWarning())
	})
}
