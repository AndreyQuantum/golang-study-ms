package ledgerclient_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerclient"
)

// slowImport - ledger.Service, импорт которого обрабатывает часть элементов и ждёт отмены ctx, как пул при таймауте.
type slowImport struct {
	ledger.Service
}

func (slowImport) partial(ctx context.Context) (ledger.ImportSummary, error) {
	<-ctx.Done()
	return ledger.ImportSummary{Accepted: 3, Rejected: 2, Errors: []ledger.ImportError{
		{Index: 1, Err: fmt.Errorf("%w: category %q", ledger.ErrBudgetExceeded, "еда")},
		{Index: 4, Err: &ledger.ValidationError{Field: "amount", Message: "amount must be positive"}},
	}}, fmt.Errorf("import interrupted after 5 of 100 transactions: %w", ctx.Err())
}

func (s slowImport) ImportTransactions(ctx context.Context, _ int64, _ []ledger.Transaction, _ int) (ledger.ImportSummary, error) {
	return s.partial(ctx)
}

func (s slowImport) ImportTransactionsCSV(ctx context.Context, _ int64, _ []byte, _ int) (ledger.ImportSummary, error) {
	return s.partial(ctx)
}

var importCalls = map[string]func(ctx context.Context, svc ledger.Service) (ledger.ImportSummary, error){
	"ImportTransactions": func(ctx context.Context, svc ledger.Service) (ledger.ImportSummary, error) {
		return svc.ImportTransactions(ctx, testUser, []ledger.Transaction{{Amount: 1, Category: "x", Date: day(1)}}, 4)
	},
	"ImportTransactionsCSV": func(ctx context.Context, svc ledger.Service) (ledger.ImportSummary, error) {
		return svc.ImportTransactionsCSV(ctx, testUser, []byte("date,category,amount\n2025-09-01,x,1\n"), 4)
	},
}

// При таймауте клиент получает частичную сводку, как и вызов сервиса в процессе: gateway отдаст её в ответе 504.
func TestImportTimeoutReturnsPartialSummary(t *testing.T) {
	want := summaryOutcome{Accepted: 3, Rejected: 2, Err: outcome{Kind: "deadline"}, Errors: []itemOutcome{
		{1, outcome{Kind: "budget_exceeded"}},
		{4, outcome{"validation", "amount", "amount must be positive"}},
	}}
	for name, call := range importCalls {
		t.Run(name, func(t *testing.T) {
			impls := map[string]ledger.Service{
				"in-process": slowImport{},
				"grpc":       ledgerclient.New(dial(t, slowImport{})),
			}
			for implName, svc := range impls {
				t.Run(implName, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
					defer cancel()
					s, err := call(ctx, svc)
					assert.ErrorIs(t, err, context.DeadlineExceeded)
					assert.Equal(t, want, summarize(s, err))
				})
			}
		})
	}
}

func TestImportReturnsBeforeClientDeadline(t *testing.T) {
	svc := ledgerclient.New(dial(t, slowImport{}))
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err := importCalls["ImportTransactions"](ctx, svc)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NoError(t, ctx.Err(), "сводка должна прийти до дедлайна клиента: сервер прерывает импорт по мягкому дедлайну")
}

func TestUnavailable(t *testing.T) {
	conn, err := grpc.NewClient("passthrough:///down",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return nil, errors.New("connection refused") }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	svc := ledgerclient.New(conn)

	calls := map[string]func(ctx context.Context) error{
		"SetBudget": func(ctx context.Context) error {
			return svc.SetBudget(ctx, testUser, ledger.Budget{Category: "x", Limit: 1})
		},
		"ListBudgets": func(ctx context.Context) error {
			_, err := svc.ListBudgets(ctx, testUser)
			return err
		},
		"AddTransaction": func(ctx context.Context) error {
			_, err := svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 1, Category: "x", Date: day(1)})
			return err
		},
		"ListTransactions": func(ctx context.Context) error {
			_, err := svc.ListTransactions(ctx, testUser)
			return err
		},
		"GetReportSummary": func(ctx context.Context) error {
			_, err := svc.GetReportSummary(ctx, testUser, day(1), day(30))
			return err
		},
		"ImportTransactions": func(ctx context.Context) error {
			s, err := importCalls["ImportTransactions"](ctx, svc)
			if s.Errors == nil {
				return errors.New("Errors must not be nil")
			}
			return err
		},
		"ExportTransactionsCSV": func(ctx context.Context) error {
			_, err := svc.ExportTransactionsCSV(ctx, testUser)
			return err
		},
		"ImportTransactionsCSV": func(ctx context.Context) error {
			_, err := importCalls["ImportTransactionsCSV"](ctx, svc)
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := call(ctx)
			assert.ErrorIs(t, err, ledgerclient.ErrUnavailable)
			assert.Equal(t, codes.Unavailable, status.Code(err))
		})
	}
}

// testUser - пользователь, от имени которого тесты вызывают сервис.
const testUser int64 = 1
