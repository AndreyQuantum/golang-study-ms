package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgertest"
)

const jsonCT = "application/json; charset=utf-8"

// testUserID - пользователь, от имени которого тестовый роутер вызывает сервис.
const testUserID int64 = 1

// withUser подставляет в контекст запроса пользователя так же, как RequireJWT после проверки токена.
func withUser(id int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), userCtxKey{}, User{ID: id, Email: "test@example.com"})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// testRouter - NewRouter без проверки JWT, но с пользователем testUserID в контексте каждого запроса.
func testRouter(svc ledger.Service, opts ...RouterOption) http.Handler {
	return testRouterFor(testUserID, svc, opts...)
}

// testRouterFor - то же для произвольного пользователя (тесты изоляции).
func testRouterFor(id int64, svc ledger.Service, opts ...RouterOption) http.Handler {
	return withUser(id, NewRouter(svc, opts...))
}

func newService(t *testing.T) ledger.Service {
	t.Helper()
	return ledgertest.NewInMemory()
}

func do(t *testing.T, svc ledger.Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	testRouter(svc).ServeHTTP(rec, req)
	return rec
}

func requireJSON(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	require.Equal(t, status, rec.Code, rec.Body.String())
	assert.Equal(t, jsonCT, rec.Header().Get("Content-Type"))
}

func requireErrorBody(t *testing.T, rec *httptest.ResponseRecorder, status int) ErrorResponse {
	t.Helper()
	requireJSON(t, rec, status)
	var e ErrorResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &e))
	require.NotEmpty(t, e.Error)
	return e
}

func mustTransactions(t *testing.T, svc ledger.Service) []ledger.Transaction {
	t.Helper()
	got, err := svc.ListTransactions(context.Background(), testUserID)
	require.NoError(t, err)
	return got
}
