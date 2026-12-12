package ledgerclient_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/grpcserver"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerclient"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgertest"
)

// dial поднимает gRPC-сервер ledger поверх svc на bufconn и возвращает соединение с ним.
func dial(t *testing.T, svc ledger.Service) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	ledgerv1.RegisterLedgerServiceServer(srv, grpcserver.New(svc))
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// implementations - один и тот же ledger.Service в процессе и за gRPC (сервер + клиент на bufconn).
var implementations = []struct {
	name string
	new  func(t *testing.T) ledger.Service
}{
	{"in-process", func(*testing.T) ledger.Service { return ledgertest.NewInMemory() }},
	{"grpc", func(t *testing.T) ledger.Service { return ledgerclient.New(dial(t, ledgertest.NewInMemory())) }},
}

// outcome - ошибка в виде, по которому её различает gateway.
type outcome struct {
	Kind    string // ok, validation, budget_exceeded, deadline, canceled, other
	Field   string
	Message string
}

func classify(err error) outcome {
	var ve *ledger.ValidationError
	switch {
	case err == nil:
		return outcome{Kind: "ok"}
	case errors.Is(err, ledger.ErrBudgetExceeded):
		return outcome{Kind: "budget_exceeded"}
	case errors.As(err, &ve):
		return outcome{Kind: "validation", Field: ve.Field, Message: err.Error()}
	case errors.Is(err, context.DeadlineExceeded):
		return outcome{Kind: "deadline"}
	case errors.Is(err, context.Canceled):
		return outcome{Kind: "canceled"}
	default:
		return outcome{Kind: "other"}
	}
}

type itemOutcome struct {
	Index int
	outcome
}

type summaryOutcome struct {
	Accepted, Rejected int
	Errors             []itemOutcome
	Err                outcome
}

func summarize(s ledger.ImportSummary, err error) summaryOutcome {
	out := summaryOutcome{Accepted: s.Accepted, Rejected: s.Rejected, Errors: []itemOutcome{}, Err: classify(err)}
	for _, e := range s.Errors {
		out.Errors = append(out.Errors, itemOutcome{Index: e.Index, outcome: classify(e.Err)})
	}
	return out
}

func ptr(v float64) *float64 { return &v }

func day(d int) time.Time { return time.Date(2025, 9, d, 0, 0, 0, 0, time.UTC) }

var bg = context.Background()

// Каждый сценарий возвращает наблюдаемый результат; он должен совпасть у обеих реализаций и с ожидаемым.
var scenarios = []struct {
	name string
	run  func(t *testing.T, svc ledger.Service) any
	want any
}{
	{
		name: "budgets are upserted and listed by category",
		run: func(t *testing.T, svc ledger.Service) any {
			require.NoError(t, svc.SetBudget(bg, testUser, ledger.Budget{Category: "кино", Limit: 100}))
			require.NoError(t, svc.SetBudget(bg, testUser, ledger.Budget{Category: "еда", Limit: 400}))
			require.NoError(t, svc.SetBudget(bg, testUser, ledger.Budget{Category: "еда", Limit: 500}))
			got, err := svc.ListBudgets(bg, testUser)
			require.NoError(t, err)
			return got
		},
		want: []ledger.Budget{{UserID: testUser, Category: "еда", Limit: 500}, {UserID: testUser, Category: "кино", Limit: 100}},
	},
	{
		name: "transaction over budget is rejected",
		run: func(t *testing.T, svc ledger.Service) any {
			require.NoError(t, svc.SetBudget(bg, testUser, ledger.Budget{Category: "еда", Limit: 500}))
			saved, err := svc.AddTransaction(bg, testUser, ledger.Transaction{Amount: 450, Category: "еда", Description: "ланч", Date: day(10)})
			require.NoError(t, err)
			_, errOver := svc.AddTransaction(bg, testUser, ledger.Transaction{Amount: 50.01, Category: "еда", Date: day(11)})
			_, errLimit := svc.AddTransaction(bg, testUser, ledger.Transaction{Amount: 50, Category: "еда", Date: day(11)})
			list, err := svc.ListTransactions(bg, testUser)
			require.NoError(t, err)
			return []any{saved, classify(errOver), classify(errLimit), list}
		},
		want: []any{
			ledger.Transaction{ID: 1, UserID: testUser, Amount: 450, Category: "еда", Description: "ланч", Date: day(10)},
			outcome{Kind: "budget_exceeded"},
			outcome{Kind: "ok"},
			[]ledger.Transaction{ // репозиторий в памяти отдаёт в порядке вставки (PostgreSQL - новые сверху)
				{ID: 1, UserID: testUser, Amount: 450, Category: "еда", Description: "ланч", Date: day(10)},
				{ID: 2, UserID: testUser, Amount: 50, Category: "еда", Date: day(11)},
			},
		},
	},
	{
		name: "validation errors keep field and message",
		run: func(t *testing.T, svc ledger.Service) any {
			_, e1 := svc.AddTransaction(bg, testUser, ledger.Transaction{Amount: -1, Category: "еда", Date: day(10)})
			_, e2 := svc.AddTransaction(bg, testUser, ledger.Transaction{Amount: 1, Category: " ", Date: day(10)})
			_, e3 := svc.AddTransaction(bg, testUser, ledger.Transaction{Amount: 1, Category: "еда"})
			e4 := svc.SetBudget(bg, testUser, ledger.Budget{Category: "еда", Limit: 0})
			_, e5 := svc.GetReportSummary(bg, testUser, day(30), day(1))
			_, e6 := svc.GetReportSummary(bg, testUser, time.Time{}, day(1))
			list, err := svc.ListTransactions(bg, testUser)
			require.NoError(t, err)
			return []any{classify(e1), classify(e2), classify(e3), classify(e4), classify(e5), classify(e6), len(list)}
		},
		want: []any{
			outcome{"validation", "amount", "amount must be positive"},
			outcome{"validation", "category", "category must not be empty"},
			outcome{"validation", "date", "date must be set"},
			outcome{"validation", "limit", "limit must be positive"},
			outcome{"validation", "from", "from must not be after to"},
			outcome{"validation", "from", "from must be set"},
			0,
		},
	},
	{
		name: "report with percent of budget",
		run: func(t *testing.T, svc ledger.Service) any {
			require.NoError(t, svc.SetBudget(bg, testUser, ledger.Budget{Category: "еда", Limit: 500}))
			require.NoError(t, svc.SetBudget(bg, testUser, ledger.Budget{Category: "кино", Limit: 100}))
			for _, tx := range []ledger.Transaction{
				{Amount: 300.5, Category: "еда", Date: day(1)},
				{Amount: 149.5, Category: "еда", Date: day(30)},
				{Amount: 10, Category: "такси", Date: day(12)},
				{Amount: 99, Category: "такси", Date: time.Date(2025, 10, 1, 0, 0, 0, 0, time.UTC)},
			} {
				_, err := svc.AddTransaction(bg, testUser, tx)
				require.NoError(t, err)
			}
			got, err := svc.GetReportSummary(bg, testUser, day(1), day(30))
			require.NoError(t, err)
			return got
		},
		want: ledger.ReportSummary{From: "2025-09-01", To: "2025-09-30", Total: 460, Categories: []ledger.CategoryTotal{
			{Category: "еда", Total: 450, Budget: ptr(500), PercentOfBudget: ptr(90)},
			{Category: "кино", Total: 0, Budget: ptr(100), PercentOfBudget: ptr(0)},
			{Category: "такси", Total: 10},
		}},
	},
	{
		name: "empty report",
		run: func(t *testing.T, svc ledger.Service) any {
			got, err := svc.GetReportSummary(bg, testUser, day(1), day(30))
			require.NoError(t, err)
			return got
		},
		want: ledger.ReportSummary{From: "2025-09-01", To: "2025-09-30", Categories: []ledger.CategoryTotal{}},
	},
	{
		name: "bulk import with partial rejects",
		run: func(t *testing.T, svc ledger.Service) any {
			require.NoError(t, svc.SetBudget(bg, testUser, ledger.Budget{Category: "еда", Limit: 10}))
			s, err := svc.ImportTransactions(bg, testUser, []ledger.Transaction{
				{Amount: 10, Category: "еда", Date: day(10)},
				{Amount: 1, Category: "еда", Date: day(10)},
				{Amount: -3, Category: "такси", Date: day(10)},
				{Amount: 5, Category: "такси"},
				{Amount: 5, Category: "такси", Date: day(11)},
			}, 1)
			return summarize(s, err)
		},
		want: summaryOutcome{Accepted: 2, Rejected: 3, Err: outcome{Kind: "ok"}, Errors: []itemOutcome{
			{1, outcome{Kind: "budget_exceeded"}},
			{2, outcome{"validation", "amount", "amount must be positive"}},
			{3, outcome{"validation", "date", "date must be set"}},
		}},
	},
	{
		name: "bulk import limits",
		run: func(t *testing.T, svc ledger.Service) any {
			s0, e0 := svc.ImportTransactions(bg, testUser, nil, 4)
			s1, e1 := svc.ImportTransactions(bg, testUser, []ledger.Transaction{{Amount: 1, Category: "x", Date: day(1)}}, 0)
			s2, e2 := svc.ImportTransactions(bg, testUser, []ledger.Transaction{{Amount: 1, Category: "x", Date: day(1)}}, 33)
			s3, e3 := svc.ImportTransactions(bg, testUser, make([]ledger.Transaction, ledger.MaxImportItems+1), 4)
			return []summaryOutcome{summarize(s0, e0), summarize(s1, e1), summarize(s2, e2), summarize(s3, e3)}
		},
		want: []summaryOutcome{
			{Errors: []itemOutcome{}, Err: outcome{Kind: "ok"}},
			{Errors: []itemOutcome{}, Err: outcome{"validation", "workers", "workers must be an integer between 1 and 32"}},
			{Errors: []itemOutcome{}, Err: outcome{"validation", "workers", "workers must be an integer between 1 and 32"}},
			{Errors: []itemOutcome{}, Err: outcome{"validation", "transactions", "too many transactions: at most 1000 per request"}},
		},
	},
	{
		name: "csv import and export",
		run: func(t *testing.T, svc ledger.Service) any {
			require.NoError(t, svc.SetBudget(bg, testUser, ledger.Budget{Category: "еда", Limit: 10}))
			data := "\xef\xbb\xbfDate, Category ,amount,description,extra\n" +
				"2025-09-10,еда,10,обед,x\n" +
				"\n" +
				"2025-09-10,еда,1,перекус,x\n" +
				"2025/09/10,такси,5,,x\n" +
				"2025-09-11,такси,abc,,x\n" +
				"2025-09-12,такси,7,\"вокзал, ночью\",x\n"
			s, err := svc.ImportTransactionsCSV(bg, testUser, []byte(data), 1)
			exported, expErr := svc.ExportTransactionsCSV(bg, testUser)
			require.NoError(t, expErr)
			return []any{summarize(s, err), string(exported)}
		},
		want: []any{
			summaryOutcome{Accepted: 2, Rejected: 3, Err: outcome{Kind: "ok"}, Errors: []itemOutcome{
				{4, outcome{Kind: "budget_exceeded"}},
				{5, outcome{"validation", "date", "date must be in YYYY-MM-DD or DD.MM.YYYY format"}},
				{6, outcome{"validation", "amount", "amount must be a number"}},
			}},
			"id,date,category,amount,description\n1,2025-09-10,еда,10,обед\n2,2025-09-12,такси,7,\"вокзал, ночью\"\n",
		},
	},
	{
		name: "csv file errors",
		run: func(t *testing.T, svc ledger.Service) any {
			var out []summaryOutcome
			for _, data := range []string{"", "date,category\n2025-09-10,еда\n", "date,category,amount\n"} {
				out = append(out, summarize(svc.ImportTransactionsCSV(bg, testUser, []byte(data), 1)))
			}
			out = append(out, summarize(svc.ImportTransactionsCSV(bg, testUser, []byte("date,category,amount\n"), 0)))
			return out
		},
		want: []summaryOutcome{
			{Errors: []itemOutcome{}, Err: outcome{"validation", "file", "csv file is empty"}},
			{Errors: []itemOutcome{}, Err: outcome{"validation", "file", `missing required column "amount"`}},
			{Errors: []itemOutcome{}, Err: outcome{Kind: "ok"}},
			{Errors: []itemOutcome{}, Err: outcome{"validation", "workers", "workers must be an integer between 1 and 32"}},
		},
	},
	{
		name: "canceled context",
		run: func(t *testing.T, svc ledger.Service) any {
			ctx, cancel := context.WithCancel(bg)
			cancel()
			valid := ledger.Transaction{Amount: 1, Category: "еда", Date: day(1)}
			_, e1 := svc.AddTransaction(ctx, testUser, valid)
			e2 := svc.SetBudget(ctx, testUser, ledger.Budget{Category: "еда", Limit: 1})
			_, e3 := svc.ListTransactions(ctx, testUser)
			_, e4 := svc.GetReportSummary(ctx, testUser, day(1), day(30))
			s5, e5 := svc.ImportTransactions(ctx, testUser, []ledger.Transaction{valid}, 1)
			s6, e6 := svc.ImportTransactionsCSV(ctx, testUser, []byte("date,category,amount\n2025-09-01,еда,1\n"), 1)
			list, err := svc.ListTransactions(bg, testUser)
			require.NoError(t, err)
			return []any{classify(e1), classify(e2), classify(e3), classify(e4), summarize(s5, e5), summarize(s6, e6), len(list)}
		},
		want: []any{
			outcome{Kind: "canceled"}, outcome{Kind: "canceled"}, outcome{Kind: "canceled"}, outcome{Kind: "canceled"},
			summaryOutcome{Errors: []itemOutcome{}, Err: outcome{Kind: "canceled"}},
			summaryOutcome{Errors: []itemOutcome{}, Err: outcome{Kind: "canceled"}},
			0,
		},
	},
}

func TestContract(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			results := make(map[string]any, len(implementations))
			for _, impl := range implementations {
				t.Run(impl.name, func(t *testing.T) {
					got := sc.run(t, impl.new(t))
					results[impl.name] = got
					assert.Equal(t, sc.want, got)
				})
			}
			assert.Equal(t, results["in-process"], results["grpc"], "результаты в процессе и через gRPC должны совпадать")
		})
	}
}
