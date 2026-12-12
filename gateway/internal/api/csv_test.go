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

	"github.com/AndreyQuantum/golang-study-ms/ledger"
)

const (
	exportPath = "/api/transactions/export.csv"
	importPath = "/api/transactions/import"
	csvCT      = "text/csv; charset=utf-8"
)

// doCSV отправляет тело как есть с заданным Content-Type (пустой - без заголовка).
func doCSV(t *testing.T, svc ledger.Service, path, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	testRouter(svc).ServeHTTP(rec, req)
	return rec
}

func TestExportCSV(t *testing.T) {
	svc := newService(t)
	for _, body := range []string{
		`{"amount":2350.5,"category":"еда","description":"продукты","date":"2025-09-02"}`,
		`{"amount":1200,"category":"кино","description":"кино, попкорн","date":"2025-09-06"}`,
	} {
		requireJSON(t, do(t, svc, http.MethodPost, "/api/transactions", body), http.StatusCreated)
	}

	rec := do(t, svc, http.MethodGet, exportPath, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, csvCT, rec.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="transactions.csv"`, rec.Header().Get("Content-Disposition"))
	// тело - ровно то, что отдал сервис (порядок строк задаёт ledger)
	want, err := svc.ExportTransactionsCSV(t.Context(), testUserID)
	require.NoError(t, err)
	assert.Equal(t, string(want), rec.Body.String())
	assert.Contains(t, rec.Body.String(), "id,date,category,amount,description\n")
	assert.Contains(t, rec.Body.String(), "1,2025-09-02,еда,2350.5,продукты\n")
	assert.Contains(t, rec.Body.String(), "2,2025-09-06,кино,1200,\"кино, попкорн\"\n")
}

func TestExportCSVBodyFromService(t *testing.T) {
	svc := &fakeService{exportCSV: []byte("id,date,category,amount,description\n")}
	rec := do(t, svc, http.MethodGet, exportPath, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, csvCT, rec.Header().Get("Content-Type"))
	assert.Equal(t, "id,date,category,amount,description\n", rec.Body.String())
	assert.Equal(t, 1, svc.callCount())
}

func TestExportCSVErrorsAreJSON(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"internal", errors.New("db down"), http.StatusInternalServerError, `{"error":"internal server error"}`},
		{"deadline", fmt.Errorf("export csv: %w", context.DeadlineExceeded), http.StatusGatewayTimeout, `{"error":"request timeout"}`},
		{"canceled", context.Canceled, http.StatusGatewayTimeout, `{"error":"request timeout"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			captureLog(t)
			rec := do(t, &fakeService{err: tt.err}, http.MethodGet, exportPath, "")
			requireJSON(t, rec, tt.status)
			assert.JSONEq(t, tt.body, rec.Body.String())
			assert.Empty(t, rec.Header().Get("Content-Disposition"))
		})
	}
}

func TestImportCSVRealService(t *testing.T) {
	tests := []struct {
		name     string
		budgets  []ledger.Budget
		path     string
		body     string
		want     string
		wantRows int
	}{
		{
			name:     "all accepted",
			path:     importPath,
			body:     "date,category,amount,description\n2025-09-02,еда,10,продукты\n2025-09-03,такси,5,\n",
			want:     `{"accepted":2,"rejected":0,"errors":[]}`,
			wantRows: 2,
		},
		{
			name:     "header only",
			path:     importPath,
			body:     "date,category,amount\n",
			want:     `{"accepted":0,"rejected":0,"errors":[]}`,
			wantRows: 0,
		},
		{
			name: "partial errors with lines",
			path: importPath + "?workers=1",
			body: "\xEF\xBB\xBFDate, Category ,AMOUNT\n" +
				"2025-09-02,еда,10\n" + // 2
				"2025-09-03,еда,0\n" + // 3
				"\n" + // 4 - пустая строка пропускается
				"2025/09/03,еда,1\n" + // 5
				"2025-09-04,еда,abc\n", // 6
			want: `{"accepted":1,"rejected":3,"errors":[
				{"line":3,"error":"amount must be positive"},
				{"line":5,"error":"date must be in YYYY-MM-DD or DD.MM.YYYY format"},
				{"line":6,"error":"amount must be a number"}]}`,
			wantRows: 1,
		},
		{
			name:    "budget exceeded",
			budgets: []ledger.Budget{{Category: "еда", Limit: 15}},
			path:    importPath + "?workers=1",
			body:    "date,category,amount\n2025-09-02,еда,10\n2025-09-03,еда,10\n2025-09-04,такси,10\n",
			want: `{"accepted":2,"rejected":1,"errors":[
				{"line":3,"error":"budget exceeded"}]}`,
			wantRows: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newService(t)
			for _, b := range tt.budgets {
				require.NoError(t, svc.SetBudget(t.Context(), testUserID, b))
			}
			rec := doCSV(t, svc, tt.path, "text/csv", tt.body)
			requireJSON(t, rec, http.StatusOK)
			assert.JSONEq(t, tt.want, rec.Body.String())
			assert.Len(t, mustTransactions(t, svc), tt.wantRows)
		})
	}
}

func TestImportCSVBadRequests(t *testing.T) {
	tooManyRows := "date,category,amount\n" + strings.Repeat("2025-09-02,еда,1\n", ledger.MaxImportItems+1)
	huge := "date,category,amount\n2025-09-02,еда,1,\"" + strings.Repeat("x", maxBodyBytes) + "\"\n"
	tests := []struct {
		name        string
		path        string
		body        string
		want        string
		reachesLedg bool // ошибку файла находит сервис, остальные - gateway до вызова сервиса
	}{
		{"empty body", importPath, "", "request body must not be empty", false},
		{"too large", importPath, huge, "request body too large", false},
		{"workers zero", importPath + "?workers=0", "date,category,amount\n", workersMessage, false},
		{"workers too big", importPath + "?workers=33", "date,category,amount\n", workersMessage, false},
		{"workers text", importPath + "?workers=x", "date,category,amount\n", workersMessage, false},
		{"blank file", importPath, "\n \n", "csv file is empty", true},
		{"missing column", importPath, "date,category\n2025-09-02,еда\n", `missing required column "amount"`, true},
		{"too many rows", importPath, tooManyRows, "too many rows: at most 1000 per file", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newService(t)
			rec := doCSV(t, svc, tt.path, "text/csv", tt.body)
			requireJSON(t, rec, http.StatusBadRequest)
			assert.JSONEq(t, fmt.Sprintf(`{"error":%q}`, tt.want), rec.Body.String())
			assert.Empty(t, mustTransactions(t, svc))

			fake := &fakeService{}
			doCSV(t, fake, tt.path, "text/csv", tt.body)
			if tt.reachesLedg {
				assert.Equal(t, 1, fake.callCount())
			} else {
				assert.Zero(t, fake.callCount(), "gateway отклоняет запрос до вызова сервиса")
			}
		})
	}
}

func TestImportCSVFileErrorFromServiceIs400(t *testing.T) {
	svc := &fakeService{err: &ledger.ValidationError{Field: "file", Message: "duplicate column \"date\""}}
	rec := doCSV(t, svc, importPath, "text/csv", "date,date\n")
	requireJSON(t, rec, http.StatusBadRequest)
	assert.JSONEq(t, `{"error":"duplicate column \"date\""}`, rec.Body.String())
}

func TestImportCSVAcceptsAnyContentType(t *testing.T) {
	for _, ct := range []string{"text/csv", "text/csv; charset=utf-8", "application/octet-stream", ""} {
		t.Run("ct="+ct, func(t *testing.T) {
			svc := &fakeService{csvSummary: ledger.ImportSummary{Accepted: 1}}
			rec := doCSV(t, svc, importPath, ct, "date,category,amount\n2025-09-02,еда,1\n")
			requireJSON(t, rec, http.StatusOK)
			assert.JSONEq(t, `{"accepted":1,"rejected":0,"errors":[]}`, rec.Body.String())
		})
	}
}

func TestImportCSVPassesBodyAndWorkers(t *testing.T) {
	const body = "date,category,amount\n2025-09-02,еда,1\n"
	tests := []struct {
		query   string
		workers int
	}{
		{"", ledger.DefaultImportWorkers},
		{"?workers=1", 1},
		{"?workers=32", 32},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			svc := &fakeService{}
			requireJSON(t, doCSV(t, svc, importPath+tt.query, "text/csv", body), http.StatusOK)
			workers, data := svc.lastCSVImport()
			assert.Equal(t, tt.workers, workers)
			assert.Equal(t, body, string(data))
			deadline, ok := svc.lastCtx().Deadline()
			require.True(t, ok, "в сервис уходит контекст запроса с дедлайном")
			assert.LessOrEqual(t, time.Until(deadline), DefaultRequestTimeout)
		})
	}
}

func TestImportCSVItemErrors(t *testing.T) {
	buf := captureLog(t)
	svc := &fakeService{csvSummary: ledger.ImportSummary{Accepted: 1, Rejected: 3, Errors: []ledger.ImportError{
		{Index: 2, Err: fmt.Errorf("line 2: %w", ledger.ErrBudgetExceeded)},
		{Index: 4, Err: errors.New("pq: secret")},
		{Index: 3, Err: &ledger.ValidationError{Field: "amount", Message: "amount must be positive"}},
	}}}
	rec := doCSV(t, svc, importPath, "text/csv", "date,category,amount\n")
	requireJSON(t, rec, http.StatusOK)
	assert.JSONEq(t, `{"accepted":1,"rejected":3,"errors":[
		{"line":2,"error":"budget exceeded"},
		{"line":3,"error":"amount must be positive"},
		{"line":4,"error":"internal error"}]}`, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "secret")
	assert.Contains(t, buf.String(), "pq: secret")
}

func TestImportCSVServiceErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"internal", errors.New("db down"), http.StatusInternalServerError, `{"error":"internal server error"}`},
		{"validation", &ledger.ValidationError{Field: "workers", Message: "rejected by service"}, http.StatusBadRequest, `{"error":"rejected by service"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			captureLog(t)
			rec := doCSV(t, &fakeService{err: tt.err}, importPath, "text/csv", "date,category,amount\n")
			requireJSON(t, rec, tt.status)
			assert.JSONEq(t, tt.body, rec.Body.String())
		})
	}
}

func TestImportCSVTimeoutReturnsPartialSummary(t *testing.T) {
	for name, cause := range map[string]error{"deadline": context.DeadlineExceeded, "canceled": context.Canceled} {
		t.Run(name, func(t *testing.T) {
			captureLog(t)
			svc := &fakeService{
				csvSummary: ledger.ImportSummary{Accepted: 10, Rejected: 2, Errors: []ledger.ImportError{
					{Index: 3, Err: &ledger.ValidationError{Field: "date", Message: "date must be in YYYY-MM-DD format"}},
					{Index: 4, Err: ledger.ErrBudgetExceeded},
				}},
				err: fmt.Errorf("csv import: %w", fmt.Errorf("import interrupted: %w", cause)),
			}
			rec := doCSV(t, svc, importPath, "text/csv", "date,category,amount\n")
			requireJSON(t, rec, http.StatusGatewayTimeout)
			assert.JSONEq(t, `{"error":"request timeout","accepted":10,"rejected":2,"errors":[
				{"line":3,"error":"date must be in YYYY-MM-DD format"},
				{"line":4,"error":"budget exceeded"}]}`, rec.Body.String())
		})
	}
}

// Ошибка драйвера без ctx.Err() при уже отменённом запросе - тоже 504 со сводкой.
func TestImportCSVExpiredRequestContextMapsTo504(t *testing.T) {
	captureLog(t)
	svc := &fakeService{err: errors.New("conn closed")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, importPath, strings.NewReader("date,category,amount\n")).WithContext(ctx)
	rec := httptest.NewRecorder()
	testRouter(svc).ServeHTTP(rec, req)
	requireJSON(t, rec, http.StatusGatewayTimeout)
	assert.JSONEq(t, `{"error":"request timeout","accepted":0,"rejected":0,"errors":[]}`, rec.Body.String())
}

// blockingCSVImport - ledger.Service, чей ImportTransactionsCSV ждёт отмены ctx и возвращает частичную сводку.
type blockingCSVImport struct{ ledger.Service }

func (blockingCSVImport) ImportTransactionsCSV(ctx context.Context, _ int64, _ []byte, _ int) (ledger.ImportSummary, error) {
	<-ctx.Done()
	return ledger.ImportSummary{Accepted: 1, Rejected: 1, Errors: []ledger.ImportError{{Index: 3, Err: ledger.ErrBudgetExceeded}}},
		fmt.Errorf("csv import: %w", ctx.Err())
}

func TestImportCSVTimeoutWithRealRouterTimeout(t *testing.T) {
	captureLog(t)
	req := httptest.NewRequest(http.MethodPost, importPath, strings.NewReader("date,category,amount\n2025-09-02,еда,1\n"))
	rec := httptest.NewRecorder()
	testRouter(blockingCSVImport{newService(t)}, WithTimeout(30*time.Millisecond)).ServeHTTP(rec, req)
	requireJSON(t, rec, http.StatusGatewayTimeout)
	assert.JSONEq(t, `{"error":"request timeout","accepted":1,"rejected":1,"errors":[{"line":3,"error":"budget exceeded"}]}`, rec.Body.String())
}

func TestCSVRouteMethods(t *testing.T) {
	tests := []struct{ method, path string }{
		{http.MethodPost, exportPath},
		{http.MethodGet, importPath},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			rec := do(t, &fakeService{}, tt.method, tt.path, "")
			requireJSON(t, rec, http.StatusMethodNotAllowed)
			assert.JSONEq(t, `{"error":"method not allowed"}`, rec.Body.String())
		})
	}
}
