package ledger_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/testenv"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerapp"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgertest"
)

var svcDate = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

var _ ledger.Service = ledgertest.NewInMemory()

func svcTransactions(t *testing.T, svc ledger.Service) []ledger.Transaction {
	t.Helper()
	got, err := svc.ListTransactions(context.Background(), testUser)
	require.NoError(t, err)
	return got
}

func svcBudgets(t *testing.T, svc ledger.Service) []ledger.Budget {
	t.Helper()
	got, err := svc.ListBudgets(context.Background(), testUser)
	require.NoError(t, err)
	return got
}

func TestServiceBudgetFlow(t *testing.T) {
	ctx := context.Background()

	t.Run("exceeded", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		require.NoError(t, svc.SetBudget(ctx, testUser, ledger.Budget{Category: "еда", Limit: 5000}))
		_, err := svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 3000, Category: "еда", Date: svcDate})
		require.NoError(t, err)

		_, err = svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 2500, Category: "еда", Date: svcDate})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ledger.ErrBudgetExceeded))
		assert.Len(t, svcTransactions(t, svc), 1)
	})

	t.Run("exactly at limit", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		require.NoError(t, svc.SetBudget(ctx, testUser, ledger.Budget{Category: "еда", Limit: 5000}))
		_, err := svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 5000, Category: "еда", Date: svcDate})
		assert.NoError(t, err)
		_, err = svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 0.01, Category: "еда", Date: svcDate})
		assert.True(t, errors.Is(err, ledger.ErrBudgetExceeded))
	})

	t.Run("category without budget", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		_, err := svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 1e6, Category: "other", Date: svcDate})
		assert.NoError(t, err)
	})

	t.Run("invalid transaction not added", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		_, err := svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: -1, Category: "еда", Date: svcDate})
		var ve *ledger.ValidationError
		assert.True(t, errors.As(err, &ve))
		assert.Empty(t, svcTransactions(t, svc))
	})

	t.Run("invalid budget not saved", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		err := svc.SetBudget(ctx, testUser, ledger.Budget{Category: "еда", Limit: 0})
		var ve *ledger.ValidationError
		assert.True(t, errors.As(err, &ve))
		assert.Empty(t, svcBudgets(t, svc))
	})

	t.Run("raise limit", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		require.NoError(t, svc.SetBudget(ctx, testUser, ledger.Budget{Category: "еда", Limit: 100}))
		_, err := svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 100, Category: "еда", Date: svcDate})
		require.NoError(t, err)
		_, err = svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 50, Category: "еда", Date: svcDate})
		require.True(t, errors.Is(err, ledger.ErrBudgetExceeded))
		require.NoError(t, svc.SetBudget(ctx, testUser, ledger.Budget{Category: "еда", Limit: 200}))
		_, err = svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 50, Category: "еда", Date: svcDate})
		assert.NoError(t, err)
		assert.Len(t, svcBudgets(t, svc), 1)
	})

	t.Run("budgets sorted", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		for _, c := range []string{"яблоки", "авто", "быт"} {
			require.NoError(t, svc.SetBudget(ctx, testUser, ledger.Budget{Category: c, Limit: 1}))
		}
		got := svcBudgets(t, svc)
		require.Len(t, got, 3)
		assert.Equal(t, []string{"авто", "быт", "яблоки"}, []string{got[0].Category, got[1].Category, got[2].Category})
	})

	t.Run("sequential ids", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		for want := 1; want <= 3; want++ {
			saved, err := svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 1, Category: "x", Date: svcDate})
			require.NoError(t, err)
			assert.Equal(t, want, saved.ID)
		}
	})

	t.Run("services are independent", func(t *testing.T) {
		a, b := ledgertest.NewInMemory(), ledgertest.NewInMemory()
		require.NoError(t, a.SetBudget(ctx, testUser, ledger.Budget{Category: "еда", Limit: 10}))
		assert.Empty(t, svcBudgets(t, b))
	})
}

func TestServiceConcurrentAdd(t *testing.T) {
	svc := ledgertest.NewInMemory()
	ctx := context.Background()

	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 1, Category: "conc", Date: svcDate})
			_, _ = svc.ListTransactions(ctx, testUser)
		}()
	}
	wg.Wait()
	assert.Len(t, svcTransactions(t, svc), 50)
}

func TestServiceReport(t *testing.T) {
	svc := ledgertest.NewInMemory()
	ctx := context.Background()
	_, err := svc.AddTransaction(ctx, testUser, ledger.Transaction{Amount: 10, Category: "food", Date: svcDate})
	require.NoError(t, err)

	got, err := svc.GetReportSummary(ctx, testUser, svcDate, svcDate)
	require.NoError(t, err)
	assert.Equal(t, ledger.ReportSummary{
		From: "2026-10-01", To: "2026-10-01", Total: 10,
		Categories: []ledger.CategoryTotal{{Category: "food", Total: 10}},
	}, got)

	_, err = svc.GetReportSummary(ctx, testUser, time.Time{}, svcDate)
	var ve *ledger.ValidationError
	assert.True(t, errors.As(err, &ve))

	require.NoError(t, svc.SetBudget(ctx, testUser, ledger.Budget{Category: "food", Limit: 40}))
	got, err = svc.GetReportSummary(ctx, testUser, svcDate, svcDate)
	require.NoError(t, err)
	require.Len(t, got.Categories, 1)
	require.NotNil(t, got.Categories[0].Budget)
	require.NotNil(t, got.Categories[0].PercentOfBudget)
	assert.Equal(t, 40.0, *got.Categories[0].Budget)
	assert.Equal(t, 25.0, *got.Categories[0].PercentOfBudget)
}

func TestNewWithBadDatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:y@127.0.0.1:1/z?sslmode=disable")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	svc, closeFn, err := ledgerapp.New(ctx)
	require.Error(t, err)
	assert.Nil(t, svc)
	assert.Nil(t, closeFn)
}

func TestPublicCheckValid(t *testing.T) {
	assert.NoError(t, ledger.CheckValid(ledger.Transaction{Amount: 1, Category: "a", Date: svcDate}))
	assert.NoError(t, ledger.CheckValid(ledger.Budget{Category: "a", Limit: 1}))
	assert.Error(t, ledger.CheckValid(ledger.Budget{Category: "a", Limit: 0}))
}

func TestServiceImport(t *testing.T) {
	ctx := context.Background()
	svc := ledgertest.NewInMemory()
	require.NoError(t, svc.SetBudget(ctx, testUser, ledger.Budget{Category: "еда", Limit: 25}))

	txs := make([]ledger.Transaction, 5)
	for i := range txs {
		txs[i] = ledger.Transaction{Amount: 10, Category: "еда", Date: svcDate}
	}
	var summary ledger.ImportSummary
	summary, err := svc.ImportTransactions(ctx, testUser, txs, ledger.DefaultImportWorkers)
	require.NoError(t, err)
	assert.Equal(t, 5, summary.Accepted+summary.Rejected)
	assert.Equal(t, 2, summary.Accepted)
	for _, e := range summary.Errors {
		var ie ledger.ImportError = e
		assert.True(t, errors.Is(ie, ledger.ErrBudgetExceeded))
	}
	assert.Len(t, svcTransactions(t, svc), 2)

	_, err = svc.ImportTransactions(ctx, testUser, txs, ledger.MaxImportWorkers+1)
	var ve *ledger.ValidationError
	assert.True(t, errors.As(err, &ve))
	_, err = svc.ImportTransactions(ctx, testUser, make([]ledger.Transaction, ledger.MaxImportItems+1), 1)
	assert.True(t, errors.As(err, &ve))
}

func TestServiceCSV(t *testing.T) {
	ctx := context.Background()
	svc := ledgertest.NewInMemory()
	require.NoError(t, svc.SetBudget(ctx, testUser, ledger.Budget{Category: "еда", Limit: 15}))

	data := "\xEF\xBB\xBFDate,Category,Amount,Description\n2026-10-01,еда,10,ланч\n2026-10-01,еда,10,\n2026/10/01,такси,1,\n"
	summary, err := svc.ImportTransactionsCSV(ctx, testUser, []byte(data), 1) // один воркер: порядок строк детерминирован, иначе бюджет "съест" случайная строка
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Accepted)
	assert.Equal(t, 2, summary.Rejected)
	require.Len(t, summary.Errors, 2)
	assert.Equal(t, 3, summary.Errors[0].Index)
	assert.True(t, errors.Is(summary.Errors[0], ledger.ErrBudgetExceeded))
	assert.Equal(t, 4, summary.Errors[1].Index)
	assert.EqualError(t, summary.Errors[1].Err, "date must be in YYYY-MM-DD or DD.MM.YYYY format")

	out, err := svc.ExportTransactionsCSV(ctx, testUser)
	require.NoError(t, err)
	assert.Equal(t, "id,date,category,amount,description\n1,2026-10-01,еда,10,ланч\n", string(out))

	_, err = svc.ImportTransactionsCSV(ctx, testUser, []byte("date,amount\n"), 1)
	var ve *ledger.ValidationError
	require.True(t, errors.As(err, &ve))
	assert.Equal(t, "file", ve.Field)
}

func TestMigrateWithBadDatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:y@127.0.0.1:1/z?sslmode=disable")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	assert.Error(t, ledgerapp.Migrate(ctx))
}

func TestMigrateIsIdempotent(t *testing.T) {
	dsn := testenv.Env(t, "LEDGER_TEST_DATABASE_URL")
	t.Setenv("DATABASE_URL", dsn)
	require.NoError(t, ledgerapp.Migrate(context.Background()), "база уже мигрирована: повторный Migrate без ошибок")
	require.NoError(t, ledgerapp.Migrate(context.Background()))
}

// failingReader отдаёт часть данных и ошибку чтения: так проверяется, что сбой ридера не маскируется под ошибку JSON.
type failingReader struct{ data string }

var errBoom = errors.New("boom")

func (f *failingReader) Read(p []byte) (int, error) {
	if f.data == "" {
		return 0, errBoom
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

func TestLoadBudgets(t *testing.T) {
	ctx := context.Background()

	t.Run("valid json from file through bufio", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		f, err := os.Open("budgets.json")
		require.NoError(t, err)
		defer func() { _ = f.Close() }()

		require.NoError(t, ledger.LoadBudgets(ctx, svc, testUser, bufio.NewReader(f)))
		assert.Equal(t, []ledger.Budget{{UserID: testUser, Category: "food", Limit: 5000}, {UserID: testUser, Category: "transport", Limit: 3000}}, svcBudgets(t, svc))
	})

	t.Run("upsert existing category", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		require.NoError(t, svc.SetBudget(ctx, testUser, ledger.Budget{Category: "food", Limit: 1}))
		require.NoError(t, ledger.LoadBudgets(ctx, svc, testUser, strings.NewReader(`[{"category":"food","limit":10}]`)))
		assert.Equal(t, []ledger.Budget{{UserID: testUser, Category: "food", Limit: 10}}, svcBudgets(t, svc))
	})

	t.Run("empty array is fine", func(t *testing.T) {
		svc := ledgertest.NewInMemory()
		require.NoError(t, ledger.LoadBudgets(ctx, svc, testUser, strings.NewReader(`[]`)))
		assert.Empty(t, svcBudgets(t, svc))
	})

	tests := []struct {
		name    string
		r       io.Reader
		wantMsg string
	}{
		{"not json", strings.NewReader(`food: 5`), "load budgets"},
		{"empty input", strings.NewReader(``), "load budgets"},
		{"unknown field", strings.NewReader(`[{"category":"food","limit":5,"extra":1}]`), "load budgets"},
		{"invalid budget", strings.NewReader(`[{"category":"food","limit":0}]`), "budget #0"},
		{"second budget invalid", strings.NewReader(`[{"category":"food","limit":5},{"category":"","limit":5}]`), "budget #1"},
		{"read error", &failingReader{data: `[{"category":"fo`}, "boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := ledgertest.NewInMemory()
			err := ledger.LoadBudgets(ctx, svc, testUser, tt.r)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantMsg)
			assert.Empty(t, svcBudgets(t, svc), "при ошибке разбора ничего не сохраняется")
		})
	}

	t.Run("invalid budget keeps validation error", func(t *testing.T) {
		err := ledger.LoadBudgets(ctx, ledgertest.NewInMemory(), testUser, strings.NewReader(`[{"category":"food","limit":-1}]`))
		var ve *ledger.ValidationError
		require.True(t, errors.As(err, &ve))
	})
}

// testUser - пользователь, от имени которого тесты вызывают сервис.
const testUser int64 = 1
