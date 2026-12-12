package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

// lineErr - ошибка сводки CSV-импорта в удобном для сравнения виде.
type lineErr struct {
	line int
	msg  string
}

func lineErrs(errs []domain.ImportError) []lineErr {
	out := make([]lineErr, 0, len(errs))
	for _, e := range errs {
		msg := e.Err.Error()
		if errors.Is(e, domain.ErrBudgetExceeded) {
			msg = domain.ErrBudgetExceeded.Error() // у отказа по бюджету в тексте ещё подробности лимита
		}
		out = append(out, lineErr{e.Index, msg})
	}
	return out
}

func csvRows(n int, category string, amount float64) string {
	var b strings.Builder
	b.WriteString("date,category,amount\n")
	for range n {
		fmt.Fprintf(&b, "2026-10-01,%s,%v\n", category, amount)
	}
	return b.String()
}

func TestExportTransactionsCSV(t *testing.T) {
	ctx := context.Background()
	svc := newService()

	got, err := svc.ExportTransactionsCSV(ctx, testUser)
	require.NoError(t, err)
	assert.Equal(t, "id,date,category,amount,description\n", string(got))

	for _, tx := range []domain.Transaction{
		{Amount: 450, Category: "еда", Description: "ланч", Date: day(10, 10)},
		{Amount: 12.345, Category: "такси", Description: "a, \"b\"", Date: day(10, 1)},
	} {
		_, err := svc.AddTransaction(ctx, testUser, tx)
		require.NoError(t, err)
	}
	got, err = svc.ExportTransactionsCSV(ctx, testUser)
	require.NoError(t, err)
	// порядок - как у ListTransactions (memory - порядок вставки), сумма уже округлена сервисом
	assert.Equal(t, "id,date,category,amount,description\n"+
		"1,2026-10-10,еда,450,ланч\n"+
		"2,2026-10-01,такси,12.35,\"a, \"\"b\"\"\"\n", string(got))
}

func TestExportTransactionsCSVError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newService().ExportTransactionsCSV(ctx, testUser)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestImportTransactionsCSV(t *testing.T) {
	tests := []struct {
		name         string
		budgets      []domain.Budget
		csv          string
		workers      int
		wantAccepted int
		wantErrs     []lineErr
		wantStored   int
	}{
		{
			name:         "all rows accepted",
			csv:          "date,category,amount,description\n2026-10-01,еда,10,a\n2026-10-02,такси,5.5,\n",
			workers:      4,
			wantAccepted: 2,
			wantErrs:     []lineErr{},
			wantStored:   2,
		},
		{
			name: "parse, validation and budget errors in one summary sorted by line",
			budgets: []domain.Budget{
				{Category: "еда", Limit: 15},
			},
			csv: "date,category,amount\n" +
				"2026-10-01,еда,10\n" + // 2: принята
				"2026/10/01,еда,1\n" + // 3: дата
				"2026-10-01,еда,10\n" + // 4: бюджет (10 + 10 > 15)
				"\n" + // 5: пустая
				"2026-10-01,еда,abc\n" + // 6: не число
				"2026-10-01,такси,0\n" + // 7: валидация
				"2026-10-01,такси,3\n", // 8: принята
			workers:      1,
			wantAccepted: 2,
			wantErrs: []lineErr{
				{3, "date must be in YYYY-MM-DD or DD.MM.YYYY format"},
				{4, "budget exceeded"},
				{6, "amount must be a number"},
				{7, "amount must be positive"},
			},
			wantStored: 2,
		},
		{
			name:         "header only",
			csv:          "date,category,amount\n",
			workers:      4,
			wantAccepted: 0,
			wantErrs:     []lineErr{},
		},
		{
			name:         "only bad rows",
			csv:          "date,category,amount\nx,еда,1\n2026-10-01,,1\n",
			workers:      2,
			wantAccepted: 0,
			wantErrs:     []lineErr{{2, "date must be in YYYY-MM-DD or DD.MM.YYYY format"}, {3, "category must not be empty"}},
		},
		{
			name:         "many workers keep line numbers of budget rejects",
			budgets:      []domain.Budget{{Category: "еда", Limit: 50}},
			csv:          "date,category,amount\nbad,еда,1\n" + strings.TrimPrefix(csvRows(10, "еда", 10), "date,category,amount\n"),
			workers:      8,
			wantAccepted: 5,
			wantStored:   5,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			svc := newService()
			for _, b := range tt.budgets {
				require.NoError(t, svc.SetBudget(ctx, testUser, b))
			}

			summary, err := svc.ImportTransactionsCSV(ctx, testUser, []byte(tt.csv), tt.workers)
			require.NoError(t, err)
			assert.Equal(t, tt.wantAccepted, summary.Accepted)
			assert.Equal(t, len(summary.Errors), summary.Rejected)
			assert.NotNil(t, summary.Errors)
			if tt.wantErrs != nil {
				assert.Equal(t, tt.wantErrs, lineErrs(summary.Errors))
			}
			prev := 0
			for _, e := range summary.Errors {
				assert.Greater(t, e.Index, prev, "ошибки по возрастанию строки")
				prev = e.Index
			}
			stored, err := svc.ListTransactions(ctx, testUser)
			require.NoError(t, err)
			assert.Len(t, stored, tt.wantStored)
		})
	}
}

func TestImportTransactionsCSVBudgetRejectsMapToLines(t *testing.T) {
	ctx := context.Background()
	svc := newService()
	require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "еда", Limit: 50}))
	// строка 2 - ошибка разбора, строки 3..12 - по 10 в "еда": принимаются 5, остальные 5 - budget exceeded
	data := "date,category,amount\nbad,еда,1\n" + strings.TrimPrefix(csvRows(10, "еда", 10), "date,category,amount\n")

	summary, err := svc.ImportTransactionsCSV(ctx, testUser, []byte(data), 8)
	require.NoError(t, err)
	assert.Equal(t, 5, summary.Accepted)
	assert.Equal(t, 6, summary.Rejected)
	require.Len(t, summary.Errors, 6)
	assert.Equal(t, lineErr{2, "date must be in YYYY-MM-DD or DD.MM.YYYY format"}, lineErrs(summary.Errors)[0])
	for _, e := range summary.Errors[1:] {
		assert.ErrorIs(t, e, domain.ErrBudgetExceeded)
		assert.GreaterOrEqual(t, e.Index, 3)
		assert.LessOrEqual(t, e.Index, 12)
	}
}

func TestImportTransactionsCSVErrorsUnwrap(t *testing.T) {
	summary, err := newService().ImportTransactionsCSV(context.Background(), testUser, []byte("date,category,amount\n2026-10-01,еда,abc\n"), 1)
	require.NoError(t, err)
	require.Len(t, summary.Errors, 1)
	var ve *domain.ValidationError
	require.ErrorAs(t, summary.Errors[0], &ve)
	assert.Equal(t, "amount", ve.Field)
}

func TestImportTransactionsCSVArgumentErrors(t *testing.T) {
	tests := []struct {
		name    string
		csv     string
		workers int
		field   string
		message string
	}{
		{"zero workers", csvRows(1, "еда", 1), 0, "workers", "workers must be an integer between 1 and 32"},
		{"too many workers", csvRows(1, "еда", 1), 33, "workers", "workers must be an integer between 1 and 32"},
		{"bad workers wins over bad file", "", 0, "workers", "workers must be an integer between 1 and 32"},
		{"empty file", "", 4, "file", "csv file is empty"},
		{"no required column", "date,category\n2026-10-01,еда\n", 4, "file", `missing required column "amount"`},
		{"too many rows", csvRows(domain.MaxImportItems+1, "еда", 1), 4, "file", "too many rows: at most 1000 per file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sp := newSpy()
			summary, err := sp.service().ImportTransactionsCSV(context.Background(), testUser, []byte(tt.csv), tt.workers)
			var ve *domain.ValidationError
			require.ErrorAs(t, err, &ve)
			assert.Equal(t, tt.field, ve.Field)
			assert.Equal(t, tt.message, ve.Message)
			assert.Zero(t, summary.Accepted+summary.Rejected)
			assert.NotNil(t, summary.Errors)
			assert.Empty(t, sp.names(), "хранилище не трогается")
		})
	}
}

func TestImportTransactionsCSVCancelPartialSummary(t *testing.T) {
	bt := newBlockingTx(2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	data := "date,category,amount\n" +
		"2026-10-01,еда,1\n" + // 2: принята
		"oops,еда,1\n" + // 3: ошибка разбора
		"2026-10-01,еда,1\n" + // 4: принята
		"2026-10-01,еда,1\n" + // 5: заблокирована до отмены
		"2026-10-01,еда,1\n" // 6: не обработана

	type res struct {
		s   domain.ImportSummary
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := bt.service().ImportTransactionsCSV(ctx, testUser, []byte(data), 1)
		ch <- res{s, err}
	}()
	bt.waitEntered(t, 1)
	cancel()
	var r res
	select {
	case r = <-ch:
	case <-time.After(guard):
		t.Fatal("ImportTransactionsCSV не вернулся после отмены")
	}

	require.Error(t, r.err)
	assert.ErrorIs(t, r.err, context.Canceled)
	assert.Equal(t, 2, r.s.Accepted)
	assert.Equal(t, 1, r.s.Rejected)
	assert.Equal(t, []lineErr{{3, "date must be in YYYY-MM-DD or DD.MM.YYYY format"}}, lineErrs(r.s.Errors))
}

func TestImportTransactionsCSVCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	summary, err := newService().ImportTransactionsCSV(ctx, testUser, []byte("date,category,amount\nx,a,1\n2026-10-01,a,1\n"), 2)
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled))
	assert.Zero(t, summary.Accepted)
	assert.Equal(t, []lineErr{{2, "date must be in YYYY-MM-DD or DD.MM.YYYY format"}}, lineErrs(summary.Errors))
	assert.Equal(t, 1, summary.Rejected)
}

func TestImportTransactionsCSVWindows1251Statement(t *testing.T) {
	ctx := context.Background()
	svc := newService()
	utf8Data := "Дата операции;Категория;Сумма;Описание\n" +
		"01.09.2025;еда;-450,50;Магазин «Пятёрочка»\n" +
		"02.09.2025;зарплата;50 000,00;Аванс\n" +
		"03.09.2025;;-10;без категории\n"
	data, err := charmap.Windows1251.NewEncoder().Bytes([]byte(utf8Data))
	require.NoError(t, err)

	summary, err := svc.ImportTransactionsCSV(ctx, testUser, data, 8)
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Accepted)
	assert.Equal(t, 2, summary.Rejected)
	assert.Equal(t, []lineErr{{3, "income row skipped"}, {4, "category must not be empty"}}, lineErrs(summary.Errors))

	stored, err := svc.ListTransactions(ctx, testUser)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	assert.Equal(t, "Магазин «Пятёрочка»", stored[0].Description)
	assert.InDelta(t, 450.50, stored[0].Amount, 1e-9)
}
