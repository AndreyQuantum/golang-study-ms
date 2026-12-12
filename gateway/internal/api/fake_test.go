package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerclient"
)

// fakeService - ledger.Service с настраиваемой ошибкой; запоминает ctx последнего вызова.
// Поля защищены mutex: запросы могут обслуживаться параллельно, а тесты идут под -race.
type fakeService struct {
	err  error
	wait bool // блокироваться до отмены ctx и вернуть ctx.Err()

	importSummary ledger.ImportSummary // что вернёт ImportTransactions (Errors nil превращается в пустой срез)
	exportCSV     []byte               // что вернёт ExportTransactionsCSV
	csvSummary    ledger.ImportSummary // что вернёт ImportTransactionsCSV (Errors nil превращается в пустой срез)

	mu            sync.Mutex
	calls         int
	gotCtx        context.Context
	importWorkers int
	importInput   []ledger.Transaction
	csvWorkers    int
	csvInput      []byte
}

var _ ledger.Service = (*fakeService)(nil)

func (f *fakeService) record(ctx context.Context) error {
	f.mu.Lock()
	f.calls++
	f.gotCtx = ctx
	err, wait := f.err, f.wait
	f.mu.Unlock()
	if wait {
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

func (f *fakeService) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeService) lastCtx() context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gotCtx
}

func (f *fakeService) SetBudget(ctx context.Context, userID int64, _ ledger.Budget) error {
	return f.record(ctx)
}

func (f *fakeService) ListBudgets(ctx context.Context, userID int64) ([]ledger.Budget, error) {
	return []ledger.Budget{}, f.record(ctx)
}

func (f *fakeService) AddTransaction(ctx context.Context, userID int64, tx ledger.Transaction) (ledger.Transaction, error) {
	return tx, f.record(ctx)
}

func (f *fakeService) ListTransactions(ctx context.Context, userID int64) ([]ledger.Transaction, error) {
	return []ledger.Transaction{}, f.record(ctx)
}

func (f *fakeService) GetReportSummary(ctx context.Context, userID int64, _, _ time.Time) (ledger.ReportSummary, error) {
	return ledger.ReportSummary{}, f.record(ctx)
}

func (f *fakeService) ImportTransactions(ctx context.Context, userID int64, txs []ledger.Transaction, workers int) (ledger.ImportSummary, error) {
	f.mu.Lock()
	f.importWorkers = workers
	f.importInput = txs
	summary := f.importSummary
	f.mu.Unlock()
	if summary.Errors == nil {
		summary.Errors = []ledger.ImportError{}
	}
	return summary, f.record(ctx)
}

func (f *fakeService) ExportTransactionsCSV(ctx context.Context, userID int64) ([]byte, error) {
	f.mu.Lock()
	data := f.exportCSV
	f.mu.Unlock()
	if data == nil {
		data = []byte{}
	}
	return data, f.record(ctx)
}

func (f *fakeService) ImportTransactionsCSV(ctx context.Context, userID int64, data []byte, workers int) (ledger.ImportSummary, error) {
	f.mu.Lock()
	f.csvWorkers = workers
	f.csvInput = data
	summary := f.csvSummary
	f.mu.Unlock()
	if summary.Errors == nil {
		summary.Errors = []ledger.ImportError{}
	}
	return summary, f.record(ctx)
}

func (f *fakeService) lastCSVImport() (int, []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.csvWorkers, f.csvInput
}

func (f *fakeService) lastImport() (int, []ledger.Transaction) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.importWorkers, f.importInput
}

type endpoint struct {
	name   string
	method string
	path   string
	body   string
}

var allEndpoints = []endpoint{
	{"create transaction", http.MethodPost, "/api/transactions", `{"amount":10,"category":"еда","date":"2025-09-10"}`},
	{"list transactions", http.MethodGet, "/api/transactions", ""},
	{"create budget", http.MethodPost, "/api/budgets", `{"category":"еда","limit":100}`},
	{"list budgets", http.MethodGet, "/api/budgets", ""},
	{"report summary", http.MethodGet, "/api/reports/summary?from=2025-09-01&to=2025-09-30", ""},
}

func TestInternalErrorFromService(t *testing.T) {
	for _, ep := range allEndpoints {
		t.Run(ep.name, func(t *testing.T) {
			svc := &fakeService{err: errors.New("db down")}
			rec := do(t, svc, ep.method, ep.path, ep.body)
			requireJSON(t, rec, http.StatusInternalServerError)
			assert.JSONEq(t, `{"error":"internal server error"}`, rec.Body.String())
			assert.Equal(t, 1, svc.callCount())
		})
	}
}

func TestBudgetExceededMapsToConflict(t *testing.T) {
	svc := &fakeService{err: fmt.Errorf("category %q: %w", "еда", ledger.ErrBudgetExceeded)}
	rec := do(t, svc, http.MethodPost, "/api/transactions", allEndpoints[0].body)
	requireJSON(t, rec, http.StatusConflict)
	assert.JSONEq(t, `{"error":"budget exceeded"}`, rec.Body.String())
}

func TestValidationErrorFromServiceMapsToBadRequest(t *testing.T) {
	ve := &ledger.ValidationError{Field: "x", Message: "rejected by service"}
	for _, ep := range []endpoint{allEndpoints[0], allEndpoints[2], allEndpoints[4]} {
		t.Run(ep.name, func(t *testing.T) {
			svc := &fakeService{err: ve}
			rec := do(t, svc, ep.method, ep.path, ep.body)
			requireJSON(t, rec, http.StatusBadRequest)
			assert.JSONEq(t, `{"error":"rejected by service"}`, rec.Body.String())
		})
	}
}

type ctxKey struct{}

func TestRequestContextReachesService(t *testing.T) {
	for _, ep := range allEndpoints {
		t.Run(ep.name, func(t *testing.T) {
			svc := &fakeService{}
			var body *strings.Reader
			if ep.body != "" {
				body = strings.NewReader(ep.body)
			} else {
				body = strings.NewReader("")
			}
			req := httptest.NewRequest(ep.method, ep.path, body)
			req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, "marker"))

			rec := httptest.NewRecorder()
			testRouter(svc).ServeHTTP(rec, req)
			require.Less(t, rec.Code, 500, rec.Body.String())

			require.Equal(t, 1, svc.callCount())
			assert.Equal(t, "marker", svc.lastCtx().Value(ctxKey{}), "в сервис должен уходить контекст запроса")
			deadline, ok := svc.lastCtx().Deadline()
			require.True(t, ok, "у вызова сервиса должен быть таймаут")
			assert.LessOrEqual(t, time.Until(deadline), DefaultRequestTimeout)
		})
	}
}

func TestReportWithBadDateDoesNotCallService(t *testing.T) {
	svc := &fakeService{}
	rec := do(t, svc, http.MethodGet, "/api/reports/summary?from=bad&to=2025-09-30", "")
	requireErrorBody(t, rec, http.StatusBadRequest)
	assert.Zero(t, svc.callCount())
}

func TestContextErrorsMapToGatewayTimeout(t *testing.T) {
	errs := map[string]error{
		"deadline": context.DeadlineExceeded,
		"canceled": context.Canceled,
		"wrapped":  fmt.Errorf("wrapped: %w", context.DeadlineExceeded),
	}
	for _, ep := range allEndpoints {
		for name, cause := range errs {
			t.Run(ep.name+"/"+name, func(t *testing.T) {
				captureLog(t)
				svc := &fakeService{err: cause}
				rec := do(t, svc, ep.method, ep.path, ep.body)
				requireJSON(t, rec, http.StatusGatewayTimeout)
				assert.JSONEq(t, `{"error":"request timeout"}`, rec.Body.String())
				assert.Equal(t, 1, svc.callCount())
			})
		}
	}
}

// Драйвер или транзакция могут вернуть ошибку, не оборачивающую ctx.Err(): тогда решает состояние ctx запроса.
func TestExpiredContextMapsToGatewayTimeout(t *testing.T) {
	for _, ep := range allEndpoints {
		t.Run(ep.name, func(t *testing.T) {
			captureLog(t)
			svc := &fakeService{err: errors.New("conn closed")}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body)).WithContext(ctx)
			rec := httptest.NewRecorder()
			testRouter(svc).ServeHTTP(rec, req)
			requireJSON(t, rec, http.StatusGatewayTimeout)
			assert.JSONEq(t, `{"error":"request timeout"}`, rec.Body.String())

			// та же ошибка при живом ctx - обычная внутренняя ошибка
			rec = do(t, &fakeService{err: errors.New("conn closed")}, ep.method, ep.path, ep.body)
			requireJSON(t, rec, http.StatusInternalServerError)
		})
	}
}

func TestValidationErrorWinsOverContext(t *testing.T) {
	ve := &ledger.ValidationError{Field: "x", Message: "rejected by service"}
	svc := &fakeService{err: errors.Join(ve, context.DeadlineExceeded)}
	rec := do(t, svc, http.MethodPost, "/api/transactions", allEndpoints[0].body)
	requireJSON(t, rec, http.StatusBadRequest)
}

// Ledger за gRPC может быть недоступен (не запущен, перезапускается): это 503, а не 500.
func TestLedgerUnavailableMapsToServiceUnavailable(t *testing.T) {
	errs := map[string]error{
		"client error":        fmt.Errorf("%w: %w", ledgerclient.ErrUnavailable, status.Error(codes.Unavailable, "connection refused")),
		"wrapped sentinel":    fmt.Errorf("call: %w", ledgerclient.ErrUnavailable),
		"bare grpc status":    status.Error(codes.Unavailable, "connection refused"),
		"wrapped grpc status": fmt.Errorf("ledger: %w", status.Error(codes.Unavailable, "no connection")),
	}
	endpoints := append(append([]endpoint{}, allEndpoints...),
		endpoint{"bulk", http.MethodPost, "/api/transactions/bulk", `[{"amount":1,"category":"x","date":"2025-09-10"}]`},
		endpoint{"csv import", http.MethodPost, "/api/transactions/import", "date,category,amount\n2025-09-10,x,1\n"},
		endpoint{"csv export", http.MethodGet, "/api/transactions/export.csv", ""},
	)
	for _, ep := range endpoints {
		for name, cause := range errs {
			t.Run(ep.name+"/"+name, func(t *testing.T) {
				captureLog(t)
				svc := &fakeService{err: cause}
				rec := do(t, svc, ep.method, ep.path, ep.body)
				requireJSON(t, rec, http.StatusServiceUnavailable)
				assert.JSONEq(t, `{"error":"ledger service unavailable"}`, rec.Body.String())
			})
		}
	}
}

// Ответ ledger больше лимита gRPC (ResourceExhausted) - 500 с понятным текстом, а не generic.
func TestLedgerMessageTooLargeMapsToInternalWithText(t *testing.T) {
	errs := map[string]error{
		"client error": fmt.Errorf("%w: %w", ledgerclient.ErrMessageTooLarge, status.Error(codes.ResourceExhausted, "grpc: received message larger than max")),
		"wrapped":      fmt.Errorf("call: %w", ledgerclient.ErrMessageTooLarge),
	}
	endpoints := append(append([]endpoint{}, allEndpoints...),
		endpoint{"csv export", http.MethodGet, "/api/transactions/export.csv", ""},
	)
	for _, ep := range endpoints {
		for name, cause := range errs {
			t.Run(ep.name+"/"+name, func(t *testing.T) {
				captureLog(t)
				rec := do(t, &fakeService{err: cause}, ep.method, ep.path, ep.body)
				requireJSON(t, rec, http.StatusInternalServerError)
				assert.JSONEq(t, `{"error":"ledger response too large"}`, rec.Body.String())
			})
		}
	}
}

// userSpyService запоминает, с каким userID вызван каждый метод ("Метод:userID").
type userSpyService struct {
	fakeService
	calls []string
}

func (s *userSpyService) rec(name string, userID int64) {
	s.calls = append(s.calls, fmt.Sprintf("%s:%d", name, userID))
}

func (s *userSpyService) SetBudget(_ context.Context, userID int64, _ ledger.Budget) error {
	s.rec("SetBudget", userID)
	return nil
}

func (s *userSpyService) ListBudgets(_ context.Context, userID int64) ([]ledger.Budget, error) {
	s.rec("ListBudgets", userID)
	return []ledger.Budget{}, nil
}

func (s *userSpyService) AddTransaction(_ context.Context, userID int64, tx ledger.Transaction) (ledger.Transaction, error) {
	s.rec("AddTransaction", userID)
	return tx, nil
}

func (s *userSpyService) ListTransactions(_ context.Context, userID int64) ([]ledger.Transaction, error) {
	s.rec("ListTransactions", userID)
	return []ledger.Transaction{}, nil
}

func (s *userSpyService) GetReportSummary(_ context.Context, userID int64, _, _ time.Time) (ledger.ReportSummary, error) {
	s.rec("GetReportSummary", userID)
	return ledger.ReportSummary{Categories: []ledger.CategoryTotal{}}, nil
}

func (s *userSpyService) ImportTransactions(_ context.Context, userID int64, _ []ledger.Transaction, _ int) (ledger.ImportSummary, error) {
	s.rec("ImportTransactions", userID)
	return ledger.ImportSummary{Errors: []ledger.ImportError{}}, nil
}

func (s *userSpyService) ExportTransactionsCSV(_ context.Context, userID int64) ([]byte, error) {
	s.rec("ExportTransactionsCSV", userID)
	return []byte("id,date,category,amount,description\n"), nil
}

func (s *userSpyService) ImportTransactionsCSV(_ context.Context, userID int64, _ []byte, _ int) (ledger.ImportSummary, error) {
	s.rec("ImportTransactionsCSV", userID)
	return ledger.ImportSummary{Errors: []ledger.ImportError{}}, nil
}
