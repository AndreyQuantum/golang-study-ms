package api

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger"
)

// DefaultRequestTimeout - таймаут запроса, если он не задан через WithTimeout.
const DefaultRequestTimeout = 2 * time.Second

type routerConfig struct {
	timeout    time.Duration
	authOn     bool // задана WithAuth
	authClient authv1.AuthServiceClient
	jwtSecret  []byte
	readiness  []ReadinessCheck
}

// RouterOption настраивает NewRouter.
type RouterOption func(*routerConfig)

// WithTimeout задаёт таймаут запроса. d <= 0 игнорируется.
func WithTimeout(d time.Duration) RouterOption {
	return func(c *routerConfig) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithAuth включает аутентификацию: публичные POST /api/auth/register и /api/auth/login (вызовы gRPC AuthService
// через client) и проверку JWT секретом jwtSecret на остальных маршрутах /api/*.
//
// Без этой опции маршрутов /api/auth нет и токен не проверяется, но и пользователя в контексте не появляется
// (его кладёт RequireJWT): обработчики данных отвечают 401. Юнит-тесты подставляют пользователя своей обёрткой
// (testRouter). Gateway (main.go) передаёт WithAuth всегда.
// nil-клиент - ошибка конфигурации, NewRouter паникует; пустой секрет не отключает проверку (любой токен - 401).
func WithAuth(client authv1.AuthServiceClient, jwtSecret []byte) RouterOption {
	return func(c *routerConfig) {
		c.authOn = true
		c.authClient = client
		c.jwtSecret = append([]byte(nil), jwtSecret...)
	}
}

// NewRouter собирает HTTP API поверх ledger.Service. Обработчики данных берут пользователя из UserFromContext и передают
// его id в сервис: данные разных пользователей изолированы. Публичны всегда /ping, /ready и /swagger/*; с WithAuth публичны ещё
// /api/auth/register и /api/auth/login, а остальные /api/* требуют заголовок Authorization: Bearer <jwt>.
func NewRouter(svc ledger.Service, opts ...RouterOption) http.Handler {
	cfg := routerConfig{timeout: DefaultRequestTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.authOn && cfg.authClient == nil {
		panic("api: WithAuth: nil AuthServiceClient")
	}
	h := NewHandler(svc)
	r := chi.NewRouter()
	// Logging снаружи, чтобы в логе был итоговый статус (в том числе 504 и 500 после паники, её ловит Recoverer);
	// Timeout покрывает /ping и все /api.
	r.Use(Logging, JSONContentType, Recoverer, Timeout(cfg.timeout))

	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	})

	r.Get("/ping", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"message": "pong"})
	})

	// /ready - readiness: проверяет ledger и auth (WithReadiness); /ping остаётся liveness.
	r.Get("/ready", ready(cfg.readiness))

	// Корень сайта ведёт на документацию API: открывший адрес в браузере сразу видит Swagger UI.
	r.Get("/", rootRedirect)
	r.Get("/swagger", swaggerRedirect)
	r.Get("/swagger/", swaggerUI)
	r.Get("/swagger/openapi.yaml", swaggerSpec)
	r.Get("/swagger/{file}", swaggerFile)

	r.Route("/api", func(r chi.Router) {
		if cfg.authOn {
			ah := &authHandler{client: cfg.authClient}
			r.Post("/auth/register", ah.register)
			r.Post("/auth/login", ah.login)
		}
		r.Group(func(r chi.Router) {
			if cfg.authOn {
				r.Use(RequireJWT(cfg.jwtSecret))
			}
			r.Post("/transactions", h.createTransaction)
			r.Post("/transactions/bulk", h.bulkImport)
			r.Post("/transactions/import", h.importCSV)
			r.Get("/transactions/export.csv", h.exportCSV)
			r.Get("/transactions", h.listTransactions)
			r.Post("/budgets", h.createBudget)
			r.Get("/budgets", h.listBudgets)
			r.Get("/reports/summary", h.reportSummary)
		})
	})
	return r
}
