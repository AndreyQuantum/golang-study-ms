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
	NewRouter(svc).ServeHTTP(rec, req)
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
	got, err := svc.ListTransactions(context.Background())
	require.NoError(t, err)
	return got
}
