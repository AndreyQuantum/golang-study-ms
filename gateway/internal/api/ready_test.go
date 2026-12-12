package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func okCheck(context.Context) error { return nil }

func failCheck(context.Context) error { return errors.New("connection refused") }

func TestReady(t *testing.T) {
	tests := []struct {
		name     string
		checks   []ReadinessCheck
		wantCode int
		wantBody string
	}{
		{"no checks", nil, http.StatusOK, `{"status":"ready"}`},
		{"all ready", []ReadinessCheck{{"ledger", okCheck}, {"auth", okCheck}}, http.StatusOK, `{"status":"ready"}`},
		{"ledger down", []ReadinessCheck{{"ledger", failCheck}, {"auth", okCheck}}, http.StatusServiceUnavailable, `{"error":"ledger not ready"}`},
		{"auth down", []ReadinessCheck{{"ledger", okCheck}, {"auth", failCheck}}, http.StatusServiceUnavailable, `{"error":"auth not ready"}`},
		{"both down - first reported", []ReadinessCheck{{"ledger", failCheck}, {"auth", failCheck}}, http.StatusServiceUnavailable, `{"error":"ledger not ready"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			captureLog(t)
			h := newAuthRouter(&fakeService{}, &fakeAuthClient{}, WithReadiness(tt.checks...))
			// /ready публичный: токена нет
			rec := doWith(t, h, http.MethodGet, "/ready", "", "")
			requireJSON(t, rec, tt.wantCode)
			assert.JSONEq(t, tt.wantBody, rec.Body.String())
		})
	}
}

// Зависшая проверка обрывается через readyCheckTimeout, а не держит запрос до таймаута роутера.
func TestReadyCheckTimeout(t *testing.T) {
	captureLog(t)
	hang := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	h := NewRouter(&fakeService{}, WithTimeout(10*time.Second), WithReadiness(ReadinessCheck{Name: "ledger", Check: hang}))

	start := time.Now()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	elapsed := time.Since(start)

	requireJSON(t, rec, http.StatusServiceUnavailable)
	assert.JSONEq(t, `{"error":"ledger not ready"}`, rec.Body.String())
	assert.GreaterOrEqual(t, elapsed, readyCheckTimeout)
	assert.Less(t, elapsed, 3*time.Second)
}

func TestPingIsLivenessOnly(t *testing.T) {
	h := NewRouter(&fakeService{}, WithReadiness(ReadinessCheck{Name: "ledger", Check: failCheck}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ping", nil))
	require.Equal(t, http.StatusOK, rec.Code, "/ping не зависит от зависимостей")
}
