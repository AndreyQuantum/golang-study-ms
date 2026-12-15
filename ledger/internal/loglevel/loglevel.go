// Пакет loglevel разбирает переменную LOG_LEVEL для команд ledger и demo.
//
// Кеш пишет hit/miss через slog.Debug, а ошибки - через slog.Warn, поэтому уровень включается
// slog.SetLogLoggerLevel. Он управляет только вызовами slog (сообщения кеша); обычный log.Printf
// («connected to PostgreSQL», «ledger gRPC listening» и другие) печатается всегда и уровнем не фильтруется.
package loglevel

import (
	"fmt"
	"log/slog"
	"strings"
)

// Parse разбирает debug|info|warn|error (регистр не важен); пустая строка - info, остальное - ошибка.
func Parse(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("LOG_LEVEL=%q: допустимы debug, info, warn, error", s)
}

// Apply применяет уровень из LOG_LEVEL к slog по умолчанию и возвращает предыдущий уровень.
func Apply(s string) (prev slog.Level, err error) {
	lvl, err := Parse(s)
	if err != nil {
		return 0, err
	}
	return slog.SetLogLoggerLevel(lvl), nil
}
