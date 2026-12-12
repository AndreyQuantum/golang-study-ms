package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1"
)

const (
	registerPath = "/api/auth/register"
	loginPath    = "/api/auth/login"
	credsBody    = `{"email":"user@example.com","password":"secret123"}`
)

func TestRegisterOK(t *testing.T) {
	client := &fakeAuthClient{registerResp: &authv1.RegisterResponse{UserId: 7, Email: "user@example.com"}}
	rec := doWith(t, newAuthRouter(&fakeService{}, client), http.MethodPost, registerPath,
		`{"email":" User@Example.com ","password":"secret123"}`, "")
	requireJSON(t, rec, http.StatusCreated)
	assert.JSONEq(t, `{"id":7,"email":"user@example.com"}`, rec.Body.String())
	require.NotNil(t, client.lastRegister)
	// нормализация и валидация - дело сервиса Auth: gateway передаёт поля как есть
	assert.Equal(t, " User@Example.com ", client.lastRegister.GetEmail())
	assert.Equal(t, "secret123", client.lastRegister.GetPassword())
}

func TestLoginOK(t *testing.T) {
	client := &fakeAuthClient{loginResp: &authv1.LoginResponse{AccessToken: "jwt.token.here", TokenType: "Bearer", ExpiresIn: 86400}}
	rec := doWith(t, newAuthRouter(&fakeService{}, client), http.MethodPost, loginPath, credsBody, "")
	requireJSON(t, rec, http.StatusOK)
	assert.JSONEq(t, `{"access_token":"jwt.token.here","token_type":"Bearer","expires_in":86400}`, rec.Body.String())
	require.NotNil(t, client.lastLogin)
	assert.Equal(t, "user@example.com", client.lastLogin.GetEmail())
	assert.Equal(t, "secret123", client.lastLogin.GetPassword())
	assert.Zero(t, client.validateCalls)
}

func TestAuthErrorsMapping(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"invalid argument", status.Error(codes.InvalidArgument, "password must be at least 8 characters"),
			http.StatusBadRequest, `{"error":"password must be at least 8 characters"}`},
		{"invalid email", status.Error(codes.InvalidArgument, "email is invalid"),
			http.StatusBadRequest, `{"error":"email is invalid"}`},
		{"already exists", status.Error(codes.AlreadyExists, "user already exists"),
			http.StatusConflict, `{"error":"user already exists"}`},
		{"already exists other text", status.Error(codes.AlreadyExists, "duplicate key users_email_key"),
			http.StatusConflict, `{"error":"user already exists"}`},
		{"unauthenticated", status.Error(codes.Unauthenticated, "invalid email or password"),
			http.StatusUnauthorized, `{"error":"invalid email or password"}`},
		{"deadline", status.Error(codes.DeadlineExceeded, "context deadline exceeded"),
			http.StatusGatewayTimeout, `{"error":"request timeout"}`},
		{"canceled", status.Error(codes.Canceled, "context canceled"),
			http.StatusGatewayTimeout, `{"error":"request timeout"}`},
		{"plain ctx error", fmt.Errorf("call: %w", context.DeadlineExceeded),
			http.StatusGatewayTimeout, `{"error":"request timeout"}`},
		{"unavailable", status.Error(codes.Unavailable, "connection refused"),
			http.StatusServiceUnavailable, `{"error":"auth service unavailable"}`},
		{"internal", status.Error(codes.Internal, "pq: secret detail"),
			http.StatusInternalServerError, `{"error":"internal server error"}`},
		{"unknown code", status.Error(codes.Unimplemented, "secret detail"),
			http.StatusInternalServerError, `{"error":"internal server error"}`},
		{"not a status", errors.New("secret detail"),
			http.StatusInternalServerError, `{"error":"internal server error"}`},
	}
	for _, path := range []string{registerPath, loginPath} {
		for _, tt := range tests {
			t.Run(path+"/"+tt.name, func(t *testing.T) {
				buf := captureLog(t)
				client := &fakeAuthClient{registerErr: tt.err, loginErr: tt.err}
				rec := doWith(t, newAuthRouter(&fakeService{}, client), http.MethodPost, path, credsBody, "")
				requireJSON(t, rec, tt.status)
				assert.JSONEq(t, tt.body, rec.Body.String())
				assert.Equal(t, 1, client.callCount())
				if tt.status >= 500 {
					assert.Contains(t, buf.String(), tt.err.Error(), "подробности - только в лог")
				}
				assert.NotContains(t, buf.String(), "secret123", "пароль не попадает в лог")
			})
		}
	}
}

func TestAuthNilResponseIsInternalError(t *testing.T) {
	captureLog(t)
	client := &fakeAuthClient{} // nil-ответ без ошибки
	for _, path := range []string{registerPath, loginPath} {
		rec := doWith(t, newAuthRouter(&fakeService{}, client), http.MethodPost, path, credsBody, "")
		requireJSON(t, rec, http.StatusInternalServerError)
	}
}

func TestAuthBadBodies(t *testing.T) {
	huge := `{"email":"` + strings.Repeat("x", maxBodyBytes) + `","password":"secret123"}`
	bodies := map[string]string{
		"empty":         ``,
		"not json":      `abc`,
		"array":         `[]`,
		"unknown field": `{"email":"a@b.c","password":"secret123","admin":true}`,
		"trailing data": credsBody + ` {}`,
		"too large":     huge,
	}
	for _, path := range []string{registerPath, loginPath} {
		for name, body := range bodies {
			t.Run(path+"/"+name, func(t *testing.T) {
				client := &fakeAuthClient{}
				rec := doWith(t, newAuthRouter(&fakeService{}, client), http.MethodPost, path, body, "")
				requireErrorBody(t, rec, http.StatusBadRequest)
				assert.Zero(t, client.callCount())
			})
		}
	}
}

func TestAuthCallGetsRequestDeadline(t *testing.T) {
	client := &fakeAuthClient{loginResp: &authv1.LoginResponse{AccessToken: "t", TokenType: "Bearer", ExpiresIn: 1}}
	requireJSON(t, doWith(t, newAuthRouter(&fakeService{}, client), http.MethodPost, loginPath, credsBody, ""), http.StatusOK)
	deadline, ok := client.lastCtx().Deadline()
	require.True(t, ok)
	assert.LessOrEqual(t, time.Until(deadline), DefaultRequestTimeout)
}

func TestAuthTimeoutWithRealRouterTimeout(t *testing.T) {
	captureLog(t)
	for _, path := range []string{registerPath, loginPath} {
		t.Run(path, func(t *testing.T) {
			client := &fakeAuthClient{wait: true}
			rec := doWith(t, newAuthRouter(&fakeService{}, client, WithTimeout(30*time.Millisecond)), http.MethodPost, path, credsBody, "")
			requireJSON(t, rec, http.StatusGatewayTimeout)
			assert.JSONEq(t, `{"error":"request timeout"}`, rec.Body.String())
		})
	}
}

// Транспорт может вернуть Unavailable/Unknown, когда клиент уже отключился: решает состояние ctx запроса.
func TestAuthExpiredRequestContextMapsTo504(t *testing.T) {
	captureLog(t)
	for _, err := range []error{status.Error(codes.Unavailable, "transport closing"), errors.New("eof")} {
		client := &fakeAuthClient{loginErr: err}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodPost, loginPath, strings.NewReader(credsBody)).WithContext(ctx)
		rec := httptest.NewRecorder()
		newAuthRouter(&fakeService{}, client).ServeHTTP(rec, req)
		requireJSON(t, rec, http.StatusGatewayTimeout)
	}
}

func TestAuthRouteMethods(t *testing.T) {
	h := newAuthRouter(&fakeService{}, &fakeAuthClient{})
	for _, path := range []string{registerPath, loginPath} {
		rec := doWith(t, h, http.MethodGet, path, "", "")
		requireJSON(t, rec, http.StatusMethodNotAllowed)
	}
}

// Без WithAuth маршрутов /api/auth нет и токен не проверяется, но и пользователя в контексте нет: данные в ledger
// принадлежат пользователю, поэтому защищённые обработчики отвечают 401 и в сервис не обращаются.
func TestWithoutAuthOption(t *testing.T) {
	svc := &fakeService{}
	h := NewRouter(svc)
	requireErrorBody(t, doWith(t, h, http.MethodPost, loginPath, credsBody, ""), http.StatusNotFound)
	requireErrorBody(t, doWith(t, h, http.MethodPost, registerPath, credsBody, ""), http.StatusNotFound)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/budgets"},
		{http.MethodPost, "/api/budgets"},
		{http.MethodGet, "/api/transactions"},
		{http.MethodPost, "/api/transactions"},
		{http.MethodPost, "/api/transactions/bulk"},
		{http.MethodPost, "/api/transactions/import"},
		{http.MethodGet, "/api/transactions/export.csv"},
		{http.MethodGet, "/api/reports/summary?from=2026-10-01&to=2026-10-31"},
	} {
		rec := doWith(t, h, tc.method, tc.path, `{}`, "")
		e := requireErrorBody(t, rec, http.StatusUnauthorized)
		assert.Equal(t, "missing or invalid token", e.Error, tc.method+" "+tc.path)
	}
	assert.Zero(t, svc.callCount(), "без пользователя сервис не вызывается")
}
