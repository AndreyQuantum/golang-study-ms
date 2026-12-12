package grpcserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/memory"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
)

// logSink собирает строки лога сервера (тесты идут под -race, поэтому с mutex).
type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSink) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logSink) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// startServer поднимает Server поверх svc на bufconn и возвращает клиента и лог сервера.
func startServer(t *testing.T, svc service.Service) (ledgerv1.LedgerServiceClient, *logSink) {
	t.Helper()
	sink := &logSink{}
	s := New(svc)
	s.logf = sink.logf

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	ledgerv1.RegisterLedgerServiceServer(srv, s)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return ledgerv1.NewLedgerServiceClient(conn), sink
}

func newMemoryService() service.Service {
	st := memory.New()
	return service.New(st.Repos(), st)
}

// requireStatus проверяет код и сообщение; для InvalidArgument - ещё и поле в деталях BadRequest.
func requireStatus(t *testing.T, err error, code codes.Code, msg, field string) {
	t.Helper()
	st, ok := status.FromError(err)
	require.True(t, ok, "not a gRPC status: %v", err)
	assert.Equal(t, code, st.Code(), st.Message())
	assert.Equal(t, msg, st.Message())
	if code != codes.InvalidArgument {
		return
	}
	var br *errdetails.BadRequest
	for _, d := range st.Details() {
		if v, ok := d.(*errdetails.BadRequest); ok {
			br = v
		}
	}
	require.NotNil(t, br, "у INVALID_ARGUMENT должны быть детали BadRequest")
	require.Len(t, br.GetFieldViolations(), 1)
	assert.Equal(t, field, br.GetFieldViolations()[0].GetField())
	assert.Equal(t, msg, br.GetFieldViolations()[0].GetDescription())
}

func TestBudgets(t *testing.T) {
	client, _ := startServer(t, newMemoryService())
	ctx := context.Background()

	_, err := client.SetBudget(ctx, &ledgerv1.SetBudgetRequest{UserId: testUser, Budget: &ledgerv1.Budget{Category: "еда", Limit: 500}})
	require.NoError(t, err)
	_, err = client.SetBudget(ctx, &ledgerv1.SetBudgetRequest{UserId: testUser, Budget: &ledgerv1.Budget{Category: "кино", Limit: 100}})
	require.NoError(t, err)

	got, err := client.ListBudgets(ctx, &ledgerv1.ListBudgetsRequest{UserId: testUser})
	require.NoError(t, err)
	require.Len(t, got.GetBudgets(), 2)
	assert.Equal(t, "еда", got.GetBudgets()[0].GetCategory())
	assert.Equal(t, 500.0, got.GetBudgets()[0].GetLimit())

	tests := []struct {
		name  string
		req   *ledgerv1.SetBudgetRequest
		msg   string
		field string
	}{
		{"zero limit", &ledgerv1.SetBudgetRequest{UserId: testUser, Budget: &ledgerv1.Budget{Category: "еда"}}, "limit must be positive", "limit"},
		{"empty category", &ledgerv1.SetBudgetRequest{UserId: testUser, Budget: &ledgerv1.Budget{Limit: 1}}, "category must not be empty", "category"},
		{"no budget", &ledgerv1.SetBudgetRequest{UserId: testUser}, "limit must be positive", "limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := client.SetBudget(ctx, tt.req)
			requireStatus(t, err, codes.InvalidArgument, tt.msg, tt.field)
		})
	}
}

func TestTransactions(t *testing.T) {
	client, _ := startServer(t, newMemoryService())
	ctx := context.Background()
	_, err := client.SetBudget(ctx, &ledgerv1.SetBudgetRequest{UserId: testUser, Budget: &ledgerv1.Budget{Category: "еда", Limit: 500}})
	require.NoError(t, err)

	added, err := client.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{UserId: testUser, Transaction: &ledgerv1.Transaction{
		Amount: 450, Category: "еда", Description: "ланч", Date: "2025-09-10"}})
	require.NoError(t, err)
	assert.Positive(t, added.GetTransaction().GetId())
	assert.Equal(t, "2025-09-10", added.GetTransaction().GetDate())
	assert.Equal(t, "ланч", added.GetTransaction().GetDescription())

	tests := []struct {
		name  string
		tx    *ledgerv1.Transaction
		code  codes.Code
		msg   string
		field string
	}{
		{"budget exceeded", &ledgerv1.Transaction{Amount: 100, Category: "еда", Date: "2025-09-11"}, codes.FailedPrecondition, "budget exceeded", ""},
		{"negative amount", &ledgerv1.Transaction{Amount: -1, Category: "еда", Date: "2025-09-11"}, codes.InvalidArgument, "amount must be positive", "amount"},
		{"empty category", &ledgerv1.Transaction{Amount: 1, Date: "2025-09-11"}, codes.InvalidArgument, "category must not be empty", "category"},
		{"no date", &ledgerv1.Transaction{Amount: 1, Category: "такси"}, codes.InvalidArgument, "date must be set", "date"},
		{"bad date", &ledgerv1.Transaction{Amount: 1, Category: "такси", Date: "11.09.2025"}, codes.InvalidArgument, "date must be in YYYY-MM-DD format", "date"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := client.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{UserId: testUser, Transaction: tt.tx})
			requireStatus(t, err, tt.code, tt.msg, tt.field)
		})
	}

	list, err := client.ListTransactions(ctx, &ledgerv1.ListTransactionsRequest{UserId: testUser})
	require.NoError(t, err)
	require.Len(t, list.GetTransactions(), 1, "отклонённые транзакции не сохраняются")
	assert.Equal(t, added.GetTransaction().String(), list.GetTransactions()[0].String())
}

func TestReportSummary(t *testing.T) {
	client, _ := startServer(t, newMemoryService())
	ctx := context.Background()
	for _, b := range []*ledgerv1.Budget{{Category: "еда", Limit: 500}, {Category: "кино", Limit: 100}} {
		_, err := client.SetBudget(ctx, &ledgerv1.SetBudgetRequest{UserId: testUser, Budget: b})
		require.NoError(t, err)
	}
	for _, tx := range []*ledgerv1.Transaction{
		{Amount: 450, Category: "еда", Date: "2025-09-10"},
		{Amount: 10, Category: "такси", Date: "2025-09-12"},
		{Amount: 5, Category: "такси", Date: "2025-10-01"},
	} {
		_, err := client.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{UserId: testUser, Transaction: tx})
		require.NoError(t, err)
	}

	got, err := client.GetReportSummary(ctx, &ledgerv1.GetReportSummaryRequest{UserId: testUser, From: "2025-09-01", To: "2025-09-30"})
	require.NoError(t, err)
	assert.Equal(t, "2025-09-01", got.GetFrom())
	assert.Equal(t, "2025-09-30", got.GetTo())
	assert.Equal(t, 460.0, got.GetTotal())
	require.Len(t, got.GetCategories(), 3)

	food, film, taxi := got.GetCategories()[0], got.GetCategories()[1], got.GetCategories()[2]
	assert.Equal(t, "еда", food.GetCategory())
	require.NotNil(t, food.Budget)
	assert.Equal(t, 500.0, food.GetBudget())
	require.NotNil(t, food.PercentOfBudget)
	assert.Equal(t, 90.0, food.GetPercentOfBudget())
	assert.Equal(t, "кино", film.GetCategory())
	require.NotNil(t, film.PercentOfBudget, "процент 0 у бюджета без расходов передаётся")
	assert.Equal(t, 0.0, film.GetPercentOfBudget())
	assert.Equal(t, "такси", taxi.GetCategory())
	assert.Nil(t, taxi.Budget, "у категории без бюджета нет budget")
	assert.Nil(t, taxi.PercentOfBudget)

	tests := []struct {
		name     string
		from, to string
		msg      string
		field    string
	}{
		{"no from", "", "2025-09-30", "from must be set", "from"},
		{"no to", "2025-09-01", "", "to must be set", "to"},
		{"from after to", "2025-10-01", "2025-09-30", "from must not be after to", "from"},
		{"bad from", "01.09.2025", "2025-09-30", "from must be in YYYY-MM-DD format", "from"},
		{"bad to", "2025-09-01", "30.09.2025", "to must be in YYYY-MM-DD format", "to"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := client.GetReportSummary(ctx, &ledgerv1.GetReportSummaryRequest{UserId: testUser, From: tt.from, To: tt.to})
			requireStatus(t, err, codes.InvalidArgument, tt.msg, tt.field)
		})
	}
}

func TestImportTransactions(t *testing.T) {
	client, _ := startServer(t, newMemoryService())
	ctx := context.Background()
	_, err := client.SetBudget(ctx, &ledgerv1.SetBudgetRequest{UserId: testUser, Budget: &ledgerv1.Budget{Category: "еда", Limit: 10}})
	require.NoError(t, err)

	resp, err := client.ImportTransactions(ctx, &ledgerv1.ImportTransactionsRequest{UserId: testUser, Workers: 1, Transactions: []*ledgerv1.Transaction{
		{Amount: 10, Category: "еда", Date: "2025-09-10"},
		{Amount: 1, Category: "еда", Date: "2025-09-10"},    // превышение бюджета
		{Amount: -1, Category: "такси", Date: "2025-09-10"}, // валидация
		{Amount: 5, Category: "такси", Date: "10.09.2025"},  // неверная дата: отказ по элементу, а не всего вызова
		{Amount: 5, Category: "такси", Date: "2025-09-10"},
	}})
	require.NoError(t, err)
	s := resp.GetSummary()
	assert.Equal(t, int64(2), s.GetAccepted())
	assert.Equal(t, int64(3), s.GetRejected())
	assert.False(t, s.GetInterrupted())
	assert.Empty(t, s.GetReason())
	want := []*ledgerv1.ImportError{
		{Index: 1, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_BUDGET_EXCEEDED, Message: "budget exceeded"},
		{Index: 2, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_VALIDATION, Field: "amount", Message: "amount must be positive"},
		{Index: 3, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_VALIDATION, Field: "date", Message: "date must be in YYYY-MM-DD format"},
	}
	require.Len(t, s.GetErrors(), len(want))
	for i := range want {
		assert.Equal(t, want[i].String(), s.GetErrors()[i].String())
	}

	tests := []struct {
		name  string
		req   *ledgerv1.ImportTransactionsRequest
		msg   string
		field string
	}{
		{"zero workers", &ledgerv1.ImportTransactionsRequest{UserId: testUser, Workers: 0}, "workers must be an integer between 1 and 32", "workers"},
		{"too many workers", &ledgerv1.ImportTransactionsRequest{UserId: testUser, Workers: 33}, "workers must be an integer between 1 and 32", "workers"},
		{"too many items", &ledgerv1.ImportTransactionsRequest{UserId: testUser, Workers: 1, Transactions: manyTransactions(domain.MaxImportItems + 1)},
			"too many transactions: at most 1000 per request", "transactions"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := client.ImportTransactions(ctx, tt.req)
			requireStatus(t, err, codes.InvalidArgument, tt.msg, tt.field)
		})
	}
}

func TestCSV(t *testing.T) {
	client, _ := startServer(t, newMemoryService())
	ctx := context.Background()
	_, err := client.SetBudget(ctx, &ledgerv1.SetBudgetRequest{UserId: testUser, Budget: &ledgerv1.Budget{Category: "еда", Limit: 10}})
	require.NoError(t, err)

	data := "date,category,amount,description\n" +
		"2025-09-10,еда,10,обед\n" +
		"2025-09-10,еда,1,перекус\n" +
		"2025/09/10,такси,5,\n" +
		"2025-09-11,такси,abc,\n" +
		"2025-09-12,такси,7,вокзал\n"
	resp, err := client.ImportTransactionsCSV(ctx, &ledgerv1.ImportTransactionsCSVRequest{UserId: testUser, Data: []byte(data), Workers: 1}) // один воркер: порядок вставки определён
	require.NoError(t, err)
	s := resp.GetSummary()
	assert.Equal(t, int64(2), s.GetAccepted())
	assert.Equal(t, int64(3), s.GetRejected())
	want := []*ledgerv1.ImportError{
		{Index: 3, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_BUDGET_EXCEEDED, Message: "budget exceeded"},
		{Index: 4, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_VALIDATION, Field: "date", Message: "date must be in YYYY-MM-DD or DD.MM.YYYY format"},
		{Index: 5, Kind: ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_VALIDATION, Field: "amount", Message: "amount must be a number"},
	}
	require.Len(t, s.GetErrors(), len(want))
	for i := range want {
		assert.Equal(t, want[i].String(), s.GetErrors()[i].String())
	}

	exp, err := client.ExportTransactionsCSV(ctx, &ledgerv1.ExportTransactionsCSVRequest{UserId: testUser})
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(exp.GetData())), "\n")
	require.Len(t, lines, 3)
	assert.Equal(t, "id,date,category,amount,description", lines[0])
	assert.Contains(t, string(exp.GetData()), "2025-09-12,такси,7,вокзал")

	fileErrors := []struct {
		name string
		data string
		msg  string
	}{
		{"empty", "", "csv file is empty"},
		{"missing column", "date,category\n2025-09-10,еда\n", `missing required column "amount"`},
	}
	for _, tt := range fileErrors {
		t.Run(tt.name, func(t *testing.T) {
			_, err := client.ImportTransactionsCSV(ctx, &ledgerv1.ImportTransactionsCSVRequest{UserId: testUser, Data: []byte(tt.data), Workers: 1})
			requireStatus(t, err, codes.InvalidArgument, tt.msg, "file")
		})
	}
}

func manyTransactions(n int) []*ledgerv1.Transaction {
	out := make([]*ledgerv1.Transaction, n)
	for i := range out {
		out[i] = &ledgerv1.Transaction{Amount: 1, Category: "x", Date: "bad"} // даже с неверными датами лимит проверяется по всему пакету
	}
	return out
}

// fakeService - service.Service, все методы которого возвращают err, а импорт - заданную функцию.
type fakeService struct {
	service.Service
	err      error
	importFn func(ctx context.Context) (domain.ImportSummary, error)
}

func (f *fakeService) SetBudget(context.Context, int64, domain.Budget) error { return f.err }
func (f *fakeService) ListBudgets(context.Context, int64) ([]domain.Budget, error) {
	return nil, f.err
}
func (f *fakeService) AddTransaction(context.Context, int64, domain.Transaction) (domain.Transaction, error) {
	return domain.Transaction{}, f.err
}
func (f *fakeService) ListTransactions(context.Context, int64) ([]domain.Transaction, error) {
	return nil, f.err
}
func (f *fakeService) GetReportSummary(context.Context, int64, time.Time, time.Time) (domain.ReportSummary, error) {
	return domain.ReportSummary{}, f.err
}
func (f *fakeService) ExportTransactionsCSV(context.Context, int64) ([]byte, error) {
	return nil, f.err
}
func (f *fakeService) ImportTransactions(ctx context.Context, _ int64, _ []domain.Transaction, _ int) (domain.ImportSummary, error) {
	if f.importFn != nil {
		return f.importFn(ctx)
	}
	return domain.ImportSummary{Errors: []domain.ImportError{}}, f.err
}
func (f *fakeService) ImportTransactionsCSV(ctx context.Context, _ int64, _ []byte, _ int) (domain.ImportSummary, error) {
	return f.ImportTransactions(ctx, testUser, nil, 1)
}

// call вызывает каждый метод сервера с корректным запросом и возвращает ошибку.
var calls = map[string]func(context.Context, ledgerv1.LedgerServiceClient) error{
	"SetBudget": func(ctx context.Context, c ledgerv1.LedgerServiceClient) error {
		_, err := c.SetBudget(ctx, &ledgerv1.SetBudgetRequest{UserId: testUser, Budget: &ledgerv1.Budget{Category: "x", Limit: 1}})
		return err
	},
	"ListBudgets": func(ctx context.Context, c ledgerv1.LedgerServiceClient) error {
		_, err := c.ListBudgets(ctx, &ledgerv1.ListBudgetsRequest{UserId: testUser})
		return err
	},
	"AddTransaction": func(ctx context.Context, c ledgerv1.LedgerServiceClient) error {
		_, err := c.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{UserId: testUser, Transaction: &ledgerv1.Transaction{Amount: 1, Category: "x", Date: "2025-09-10"}})
		return err
	},
	"ListTransactions": func(ctx context.Context, c ledgerv1.LedgerServiceClient) error {
		_, err := c.ListTransactions(ctx, &ledgerv1.ListTransactionsRequest{UserId: testUser})
		return err
	},
	"GetReportSummary": func(ctx context.Context, c ledgerv1.LedgerServiceClient) error {
		_, err := c.GetReportSummary(ctx, &ledgerv1.GetReportSummaryRequest{UserId: testUser, From: "2025-09-01", To: "2025-09-30"})
		return err
	},
	"ImportTransactions": func(ctx context.Context, c ledgerv1.LedgerServiceClient) error {
		_, err := c.ImportTransactions(ctx, &ledgerv1.ImportTransactionsRequest{UserId: testUser, Workers: 1, Transactions: []*ledgerv1.Transaction{{Amount: 1, Category: "x", Date: "2025-09-10"}}})
		return err
	},
	"ExportTransactionsCSV": func(ctx context.Context, c ledgerv1.LedgerServiceClient) error {
		_, err := c.ExportTransactionsCSV(ctx, &ledgerv1.ExportTransactionsCSVRequest{UserId: testUser})
		return err
	},
	"ImportTransactionsCSV": func(ctx context.Context, c ledgerv1.LedgerServiceClient) error {
		_, err := c.ImportTransactionsCSV(ctx, &ledgerv1.ImportTransactionsCSVRequest{UserId: testUser, Workers: 1, Data: []byte("date,category,amount\n")})
		return err
	},
}

func TestErrorCodes(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		code   codes.Code
		msg    string
		field  string
		logged string
		// импорт при дедлайне и отмене отвечает сводкой (см. TestImportPartialSummaryOnSoftTimeout)
		notImport bool
	}{
		{"validation", &domain.ValidationError{Field: "amount", Message: "amount must be positive"}, codes.InvalidArgument, "amount must be positive", "amount", "", false},
		{"wrapped validation", fmt.Errorf("svc: %w", &domain.ValidationError{Field: "file", Message: "csv file is empty"}), codes.InvalidArgument, "csv file is empty", "file", "", false},
		{"budget exceeded", fmt.Errorf("%w: category %q", domain.ErrBudgetExceeded, "x"), codes.FailedPrecondition, "budget exceeded", "", "", false},
		{"deadline", fmt.Errorf("query: %w", context.DeadlineExceeded), codes.DeadlineExceeded, "context deadline exceeded", "", "", true},
		{"canceled", context.Canceled, codes.Canceled, "context canceled", "", "", true},
		{"internal", errors.New("pg: password authentication failed"), codes.Internal, "internal error", "", "pg: password authentication failed", false},
		{"validation wins over context", errors.Join(&domain.ValidationError{Field: "x", Message: "bad x"}, context.DeadlineExceeded), codes.InvalidArgument, "bad x", "x", "", false},
	}
	for _, tt := range tests {
		for method, call := range calls {
			if tt.notImport && strings.HasPrefix(method, "Import") {
				continue
			}
			t.Run(tt.name+"/"+method, func(t *testing.T) {
				client, sink := startServer(t, &fakeService{err: tt.err})
				err := call(context.Background(), client)
				requireStatus(t, err, tt.code, tt.msg, tt.field)
				if tt.logged != "" {
					assert.Contains(t, sink.all(), tt.logged, "подробности внутренней ошибки - в логе сервера")
				}
			})
		}
	}
}

// blockingImport ждёт отмены ctx и возвращает частичную сводку, как настоящий пул импорта.
func blockingImport(ctx context.Context) (domain.ImportSummary, error) {
	<-ctx.Done()
	return domain.ImportSummary{Accepted: 1, Rejected: 2, Errors: []domain.ImportError{
		{Index: 1, Err: domain.ErrBudgetExceeded},
		{Index: 2, Err: &domain.ValidationError{Field: "amount", Message: "amount must be positive"}},
	}}, fmt.Errorf("import interrupted after 3 of 10 transactions: %w", ctx.Err())
}

func TestImportPartialSummaryOnSoftTimeout(t *testing.T) {
	methods := map[string]func(ctx context.Context, c ledgerv1.LedgerServiceClient, softMs int64) (*ledgerv1.ImportSummary, error){
		"ImportTransactions": func(ctx context.Context, c ledgerv1.LedgerServiceClient, softMs int64) (*ledgerv1.ImportSummary, error) {
			resp, err := c.ImportTransactions(ctx, &ledgerv1.ImportTransactionsRequest{UserId: testUser, Workers: 1, SoftTimeoutMs: softMs,
				Transactions: []*ledgerv1.Transaction{{Amount: 1, Category: "x", Date: "2025-09-10"}}})
			return resp.GetSummary(), err
		},
		"ImportTransactionsCSV": func(ctx context.Context, c ledgerv1.LedgerServiceClient, softMs int64) (*ledgerv1.ImportSummary, error) {
			resp, err := c.ImportTransactionsCSV(ctx, &ledgerv1.ImportTransactionsCSVRequest{UserId: testUser, Workers: 1, SoftTimeoutMs: softMs, Data: []byte("x")})
			return resp.GetSummary(), err
		},
	}
	for name, call := range methods {
		t.Run(name+"/soft deadline gives partial summary", func(t *testing.T) {
			client, _ := startServer(t, &fakeService{importFn: blockingImport})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			start := time.Now()
			s, err := call(ctx, client, 50)
			require.NoError(t, err, "прерванный импорт - обычный ответ со сводкой")
			assert.Less(t, time.Since(start), 2*time.Second, "сервер должен соблюдать мягкий дедлайн")
			assert.True(t, s.GetInterrupted())
			assert.Equal(t, "deadline exceeded", s.GetReason())
			assert.Equal(t, int64(1), s.GetAccepted())
			assert.Equal(t, int64(2), s.GetRejected())
			require.Len(t, s.GetErrors(), 2)
			assert.Equal(t, ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_BUDGET_EXCEEDED, s.GetErrors()[0].GetKind())
			assert.Equal(t, ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_VALIDATION, s.GetErrors()[1].GetKind())
		})

		t.Run(name+"/canceled inside service", func(t *testing.T) {
			client, _ := startServer(t, &fakeService{importFn: func(context.Context) (domain.ImportSummary, error) {
				return domain.ImportSummary{Accepted: 2, Errors: []domain.ImportError{}}, fmt.Errorf("interrupted: %w", context.Canceled)
			}})
			s, err := call(context.Background(), client, 0)
			require.NoError(t, err)
			assert.True(t, s.GetInterrupted())
			assert.Equal(t, "canceled", s.GetReason())
			assert.Equal(t, int64(2), s.GetAccepted())
		})

		t.Run(name+"/without soft deadline the client deadline wins", func(t *testing.T) {
			client, _ := startServer(t, &fakeService{importFn: blockingImport})
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			_, err := call(ctx, client, 0)
			assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
		})
	}
}

func TestSoftTimeoutIsAppliedToServiceContext(t *testing.T) {
	var got time.Duration
	client, _ := startServer(t, &fakeService{importFn: func(ctx context.Context) (domain.ImportSummary, error) {
		dl, ok := ctx.Deadline()
		require.True(t, ok)
		got = time.Until(dl)
		return domain.ImportSummary{Errors: []domain.ImportError{}}, nil
	}})
	err := calls["ImportTransactions"](context.Background(), clientWithSoft{client, 1500})
	require.NoError(t, err)
	assert.InDelta(t, 1500*time.Millisecond, got, float64(500*time.Millisecond))
}

// clientWithSoft подставляет soft_timeout_ms в запрос ImportTransactions.
type clientWithSoft struct {
	ledgerv1.LedgerServiceClient
	softMs int64
}

func (c clientWithSoft) ImportTransactions(ctx context.Context, in *ledgerv1.ImportTransactionsRequest, opts ...grpc.CallOption) (*ledgerv1.ImportTransactionsResponse, error) {
	in.SoftTimeoutMs = c.softMs
	return c.LedgerServiceClient.ImportTransactions(ctx, in, opts...)
}

// testUser - пользователь, от имени которого тесты вызывают сервис.
const testUser int64 = 1
