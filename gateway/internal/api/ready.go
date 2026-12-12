package api

import (
	"context"
	"log"
	"net/http"
	"time"
)

// readyCheckTimeout - предел одной проверки готовности зависимости.
const readyCheckTimeout = time.Second

// ReadinessCheck - проверка зависимости для GET /ready: Name входит в текст ответа ("<Name> not ready"),
// Check возвращает nil, если зависимость готова принимать запросы.
type ReadinessCheck struct {
	Name  string
	Check func(ctx context.Context) error
}

// WithReadiness задаёт проверки готовности для GET /ready; выполняются по порядку, первая неудача - 503.
// Без проверок /ready отвечает 200, как /ping.
func WithReadiness(checks ...ReadinessCheck) RouterOption {
	return func(c *routerConfig) { c.readiness = append(c.readiness, checks...) }
}

// ready отвечает 200 {"status":"ready"}, если все зависимости готовы, иначе 503 {"error":"<имя> not ready"}.
// В отличие от /ping (liveness: процесс жив) это readiness: gateway может работать, но не уметь обслуживать запросы.
func ready(checks []ReadinessCheck) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for _, c := range checks {
			ctx, cancel := context.WithTimeout(r.Context(), readyCheckTimeout)
			err := c.Check(ctx)
			cancel()
			if err != nil {
				log.Printf("ready: %s: %v", c.Name, err)
				writeError(w, http.StatusServiceUnavailable, c.Name+" not ready")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	}
}
