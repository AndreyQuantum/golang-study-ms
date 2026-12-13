package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequireJWT(t *testing.T) {
	valid := validToken(t)
	tests := []struct {
		name          string
		authorization string
		wantOK        bool
	}{
		{"no header", "", false},
		{"basic scheme", "Basic dXNlcjpwYXNz", false},
		{"token without scheme", valid, false},
		{"bearer without token", "Bearer", false},
		{"bearer with spaces only", "Bearer    ", false},
		{"garbage", "Bearer not.a.jwt", false},
		{"other secret", "Bearer " + issueToken(t, []byte("another-secret-0123456789abcdef-xyz"), 42, "user@example.com", time.Now()), false},
		{"expired", "Bearer " + issueToken(t, testSecret, 42, "user@example.com", time.Now().Add(-48*time.Hour)), false},
		{"issued in future", "Bearer " + issueToken(t, testSecret, 42, "user@example.com", time.Now().Add(time.Hour)), false},
		{"two tokens", "Bearer " + valid + " " + valid, false},
		{"valid", "Bearer " + valid, true},
		{"scheme lower case", "bearer " + valid, true},
		{"scheme upper case", "BEARER " + valid, true},
		{"extra spaces", "Bearer   " + valid + "  ", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				called bool
				user   User
				ok     bool
			)
			h := RequireJWT(testSecret)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				user, ok = UserFromContext(r.Context())
				w.WriteHeader(http.StatusOK)
			}))
			req := httptest.NewRequest(http.MethodGet, "/api/budgets", nil)
			if tt.authorization != "" {
				req.Header.Set("Authorization", tt.authorization)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if !tt.wantOK {
				requireJSON(t, rec, http.StatusUnauthorized)
				assert.JSONEq(t, `{"error":"missing or invalid token"}`, rec.Body.String())
				assert.Equal(t, "Bearer", rec.Header().Get("WWW-Authenticate"))
				assert.False(t, called, "handler не вызывается без валидного токена")
				return
			}
			require.Equal(t, http.StatusOK, rec.Code)
			require.True(t, called)
			require.True(t, ok, "пользователь лежит в контексте")
			assert.Equal(t, User{ID: 42, Email: "user@example.com"}, user)
		})
	}
}

func TestUserFromContextEmpty(t *testing.T) {
	_, ok := UserFromContext(context.Background())
	assert.False(t, ok)
}

// protectedEndpoints - все маршруты /api/*, кроме /api/auth/*, с запросами, на которые сервис отвечает 2xx.
var protectedEndpoints = []endpoint{
	{"create transaction", http.MethodPost, "/api/transactions", `{"amount":10,"category":"еда","date":"2025-09-10"}`},
	{"list transactions", http.MethodGet, "/api/transactions", ""},
	{"bulk import", http.MethodPost, "/api/transactions/bulk", `[]`},
	{"csv import", http.MethodPost, "/api/transactions/import", "date,category,amount\n"},
	{"csv export", http.MethodGet, "/api/transactions/export.csv", ""},
	{"create budget", http.MethodPost, "/api/budgets", `{"category":"еда","limit":100}`},
	{"list budgets", http.MethodGet, "/api/budgets", ""},
	{"report summary", http.MethodGet, "/api/reports/summary?from=2025-09-01&to=2025-09-30", ""},
}

func TestProtectedRoutesRequireToken(t *testing.T) {
	for _, ep := range protectedEndpoints {
		t.Run(ep.name, func(t *testing.T) {
			svc := &fakeService{}
			h := newAuthRouter(svc, &fakeAuthClient{})

			for _, authorization := range []string{"", "Bearer garbage", "Basic x"} {
				rec := doWith(t, h, ep.method, ep.path, ep.body, authorization)
				requireJSON(t, rec, http.StatusUnauthorized)
				assert.JSONEq(t, `{"error":"missing or invalid token"}`, rec.Body.String())
				assert.Equal(t, "Bearer", rec.Header().Get("WWW-Authenticate"))
			}
			assert.Zero(t, svc.callCount(), "без токена сервис не вызывается")

			rec := doWith(t, h, ep.method, ep.path, ep.body, "Bearer "+validToken(t))
			require.Less(t, rec.Code, 300, rec.Body.String())
			assert.Equal(t, 1, svc.callCount())
		})
	}
}

// Список protectedEndpoints покрывает все маршруты /api/*, кроме /api/auth/*: новый маршрут без записи в списке роняет тест.
func TestProtectedEndpointsListIsComplete(t *testing.T) {
	routes := routeSet(t, newAuthRouter(&fakeService{}, &fakeAuthClient{}))
	listed := map[string]bool{}
	for _, ep := range protectedEndpoints {
		listed[ep.method+" "+strings.SplitN(ep.path, "?", 2)[0]] = true
	}
	for route := range routes {
		if strings.Contains(route, " /api/") && !strings.Contains(route, " /api/auth/") {
			assert.True(t, listed[route], "маршрут %s не проверяется на 401", route)
		}
	}
}

func TestPublicRoutesWithAuthEnabled(t *testing.T) {
	tests := []struct {
		method, path, body string
		status             int
	}{
		{http.MethodGet, "/ping", "", http.StatusOK},
		{http.MethodGet, "/swagger/", "", http.StatusOK},
		{http.MethodGet, "/swagger/openapi.yaml", "", http.StatusOK},
		{http.MethodGet, "/swagger", "", http.StatusMovedPermanently},
		{http.MethodPost, registerPath, credsBody, http.StatusCreated},
		{http.MethodPost, loginPath, credsBody, http.StatusOK},
	}
	client := &fakeAuthClient{
		registerResp: &registerOK,
		loginResp:    &loginOK,
	}
	h := newAuthRouter(&fakeService{}, client)
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			rec := doWith(t, h, tt.method, tt.path, tt.body, "")
			assert.Equal(t, tt.status, rec.Code, rec.Body.String())
			assert.Empty(t, rec.Header().Get("WWW-Authenticate"))
		})
	}
}

// Публичные маршруты не смотрят на заголовок: мусорный токен не мешает войти.
func TestPublicRoutesIgnoreBadToken(t *testing.T) {
	h := newAuthRouter(&fakeService{}, &fakeAuthClient{loginResp: &loginOK})
	requireJSON(t, doWith(t, h, http.MethodPost, loginPath, credsBody, "Bearer garbage"), http.StatusOK)
	requireJSON(t, doWith(t, h, http.MethodGet, "/ping", "", "Bearer garbage"), http.StatusOK)
}

func TestHandlerSeesUserInContext(t *testing.T) {
	svc := &fakeService{}
	h := newAuthRouter(svc, &fakeAuthClient{})
	rec := doWith(t, h, http.MethodGet, "/api/budgets", "", "Bearer "+validToken(t))
	requireJSON(t, rec, http.StatusOK)
	user, ok := UserFromContext(svc.lastCtx())
	require.True(t, ok, "контекст с пользователем доходит до сервиса")
	assert.Equal(t, User{ID: 42, Email: "user@example.com"}, user)
}

func TestLoggingWritesUserID(t *testing.T) {
	buf := captureLog(t)
	h := newAuthRouter(&fakeService{}, &fakeAuthClient{})
	requireJSON(t, doWith(t, h, http.MethodGet, "/api/budgets", "", "Bearer "+validToken(t)), http.StatusOK)
	assert.Contains(t, buf.String(), "GET /api/budgets 200")
	assert.Contains(t, buf.String(), "user=42")

	buf.Reset()
	requireJSON(t, doWith(t, h, http.MethodGet, "/api/budgets", "", ""), http.StatusUnauthorized)
	assert.Contains(t, buf.String(), "GET /api/budgets 401")
	assert.NotContains(t, buf.String(), "user=")
	assert.NotContains(t, buf.String(), "Bearer")
}

// Без WithAuth токен не нужен и не проверяется.
func TestNoJWTWithoutAuthOption(t *testing.T) {
	for _, ep := range protectedEndpoints {
		rec := do(t, &fakeService{}, ep.method, ep.path, ep.body)
		assert.Less(t, rec.Code, 300, ep.name)
	}
}

// WithAuth с nil-клиентом - ошибка конфигурации: защита не должна молча выключаться.
func TestWithAuthNilClientPanics(t *testing.T) {
	assert.PanicsWithValue(t, "api: WithAuth: nil AuthServiceClient", func() {
		NewRouter(&fakeService{}, WithAuth(nil, testSecret))
	})
}

// Пустой секрет не отключает проверку: любой токен отклоняется.
func TestWithAuthEmptySecretRejectsAll(t *testing.T) {
	svc := &fakeService{}
	h := NewRouter(svc, WithAuth(&fakeAuthClient{}, nil))
	rec := doWith(t, h, http.MethodGet, "/api/budgets", "", "Bearer "+issueToken(t, testSecret, 1, "a@b.c", time.Now()))
	requireJSON(t, rec, http.StatusUnauthorized)
	assert.Zero(t, svc.callCount())
}
