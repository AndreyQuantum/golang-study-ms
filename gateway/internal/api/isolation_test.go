package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHTTPIsolatesUsers: два пользователя с разными JWT работают с одним сервисом ledger и не видят друг друга.
func TestHTTPIsolatesUsers(t *testing.T) {
	svc := newService(t)
	h := newAuthRouter(svc, &fakeAuthClient{})
	tokA := "Bearer " + issueToken(t, testSecret, 1, "a@example.com", time.Now())
	tokB := "Bearer " + issueToken(t, testSecret, 2, "b@example.com", time.Now())

	rec := doWith(t, h, http.MethodPost, "/api/budgets", `{"category":"food","limit":100}`, tokA)
	requireJSON(t, rec, http.StatusCreated)
	rec = doWith(t, h, http.MethodPost, "/api/transactions", `{"amount":90,"category":"food","date":"2026-10-01","description":"A"}`, tokA)
	requireJSON(t, rec, http.StatusCreated)

	t.Run("B sees nothing of A", func(t *testing.T) {
		for _, path := range []string{"/api/transactions", "/api/budgets"} {
			rec := doWith(t, h, http.MethodGet, path, "", tokB)
			requireJSON(t, rec, http.StatusOK)
			assert.JSONEq(t, `[]`, rec.Body.String(), path)
		}
		rec := doWith(t, h, http.MethodGet, "/api/reports/summary?from=2026-10-01&to=2026-10-31", "", tokB)
		requireJSON(t, rec, http.StatusOK)
		assert.JSONEq(t, `{"from":"2026-10-01","to":"2026-10-31","total":0,"categories":[]}`, rec.Body.String())

		rec = doWith(t, h, http.MethodGet, "/api/transactions/export.csv", "", tokB)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.NotContains(t, rec.Body.String(), "food")
	})

	t.Run("A still sees own data", func(t *testing.T) {
		rec := doWith(t, h, http.MethodGet, "/api/transactions", "", tokA)
		requireJSON(t, rec, http.StatusOK)
		var got []TransactionResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Len(t, got, 1)
		assert.Equal(t, "A", got[0].Description)
	})

	t.Run("B writes do not touch A budget", func(t *testing.T) {
		// у B нет лимита: 500 проходит; лимит A (100) остаток 10 не меняется
		rec := doWith(t, h, http.MethodPost, "/api/transactions", `{"amount":500,"category":"food","date":"2026-10-02"}`, tokB)
		requireJSON(t, rec, http.StatusCreated)
		rec = doWith(t, h, http.MethodPost, "/api/transactions", `{"amount":11,"category":"food","date":"2026-10-03"}`, tokA)
		requireErrorBody(t, rec, http.StatusConflict)
		rec = doWith(t, h, http.MethodPost, "/api/transactions", `{"amount":10,"category":"food","date":"2026-10-03"}`, tokA)
		requireJSON(t, rec, http.StatusCreated)

		rec = doWith(t, h, http.MethodGet, "/api/budgets", "", tokB)
		assert.JSONEq(t, `[]`, rec.Body.String())
	})

	t.Run("bulk and csv import land at the caller", func(t *testing.T) {
		rec := doWith(t, h, http.MethodPost, "/api/transactions/bulk", `[{"amount":1,"category":"taxi","date":"2026-10-05"}]`, tokB)
		requireJSON(t, rec, http.StatusOK)
		rec = doWith(t, h, http.MethodPost, "/api/transactions/import", "date,category,amount\n2026-10-06,gym,2\n", tokB)
		requireJSON(t, rec, http.StatusOK)

		rec = doWith(t, h, http.MethodGet, "/api/transactions/export.csv", "", tokA)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.NotContains(t, rec.Body.String(), "taxi")
		assert.NotContains(t, rec.Body.String(), "gym")
		rec = doWith(t, h, http.MethodGet, "/api/transactions/export.csv", "", tokB)
		assert.Contains(t, rec.Body.String(), "taxi")
		assert.Contains(t, rec.Body.String(), "gym")
	})
}

// TestHandlersPassUserToService: обработчики берут id из контекста (его положил RequireJWT), а не из тела запроса.
func TestHandlersPassUserToService(t *testing.T) {
	svc := &userSpyService{}
	h := testRouterFor(77, svc)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/transactions", `{"amount":1,"category":"x","date":"2026-10-01"}`},
		{http.MethodGet, "/api/transactions", ""},
		{http.MethodPost, "/api/budgets", `{"category":"x","limit":1}`},
		{http.MethodGet, "/api/budgets", ""},
		{http.MethodGet, "/api/reports/summary?from=2026-10-01&to=2026-10-31", ""},
		{http.MethodPost, "/api/transactions/bulk", `[{"amount":1,"category":"x","date":"2026-10-01"}]`},
		{http.MethodPost, "/api/transactions/import", "date,category,amount\n2026-10-01,x,1\n"},
		{http.MethodGet, "/api/transactions/export.csv", ""},
	} {
		doWith(t, h, tc.method, tc.path, tc.body, "")
	}
	assert.Equal(t, []string{
		"AddTransaction:77", "ListTransactions:77", "SetBudget:77", "ListBudgets:77", "GetReportSummary:77",
		"ImportTransactions:77", "ImportTransactionsCSV:77", "ExportTransactionsCSV:77",
	}, svc.calls)
}
