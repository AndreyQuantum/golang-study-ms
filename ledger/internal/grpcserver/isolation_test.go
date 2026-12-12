package grpcserver

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

// TestUserIDRequired: все методы отвечают INVALID_ARGUMENT с полем user_id, если user_id не положителен.
func TestUserIDRequired(t *testing.T) {
	client, _ := startServer(t, newMemoryService())
	ctx := context.Background()
	tx := &ledgerv1.Transaction{Amount: 1, Category: "x", Date: "2026-10-01"}

	for _, userID := range []int64{0, -5} {
		calls := map[string]func() error{
			"SetBudget": func() error {
				_, err := client.SetBudget(ctx, &ledgerv1.SetBudgetRequest{UserId: userID, Budget: &ledgerv1.Budget{Category: "x", Limit: 1}})
				return err
			},
			"ListBudgets": func() error {
				_, err := client.ListBudgets(ctx, &ledgerv1.ListBudgetsRequest{UserId: userID})
				return err
			},
			"AddTransaction": func() error {
				_, err := client.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{UserId: userID, Transaction: tx})
				return err
			},
			"ListTransactions": func() error {
				_, err := client.ListTransactions(ctx, &ledgerv1.ListTransactionsRequest{UserId: userID})
				return err
			},
			"GetReportSummary": func() error {
				_, err := client.GetReportSummary(ctx, &ledgerv1.GetReportSummaryRequest{UserId: userID, From: "2026-10-01", To: "2026-10-31"})
				return err
			},
			"ImportTransactions": func() error {
				_, err := client.ImportTransactions(ctx, &ledgerv1.ImportTransactionsRequest{UserId: userID, Workers: 1, Transactions: []*ledgerv1.Transaction{tx}})
				return err
			},
			"ExportTransactionsCSV": func() error {
				_, err := client.ExportTransactionsCSV(ctx, &ledgerv1.ExportTransactionsCSVRequest{UserId: userID})
				return err
			},
			"ImportTransactionsCSV": func() error {
				_, err := client.ImportTransactionsCSV(ctx, &ledgerv1.ImportTransactionsCSVRequest{UserId: userID, Workers: 1, Data: []byte("date,category,amount\n")})
				return err
			},
		}
		for name, call := range calls {
			err := call()
			st, ok := status.FromError(err)
			require.True(t, ok, name)
			assert.Equal(t, codes.InvalidArgument, st.Code(), "%s user_id=%d", name, userID)
			var field string
			for _, d := range st.Details() {
				if br, ok := d.(*errdetails.BadRequest); ok {
					field = br.GetFieldViolations()[0].GetField()
				}
			}
			assert.Equal(t, "user_id", field, name)
		}
	}
}

// TestGRPCIsolatesUsers: через gRPC пользователь 2 не видит и не меняет данные пользователя 1.
func TestGRPCIsolatesUsers(t *testing.T) {
	client, _ := startServer(t, newMemoryService())
	ctx := context.Background()

	_, err := client.SetBudget(ctx, &ledgerv1.SetBudgetRequest{UserId: 1, Budget: &ledgerv1.Budget{Category: "food", Limit: 100}})
	require.NoError(t, err)
	_, err = client.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{UserId: 1, Transaction: &ledgerv1.Transaction{Amount: 90, Category: "food", Date: "2026-10-01"}})
	require.NoError(t, err)

	b2, err := client.ListBudgets(ctx, &ledgerv1.ListBudgetsRequest{UserId: 2})
	require.NoError(t, err)
	assert.Empty(t, b2.GetBudgets())
	t2, err := client.ListTransactions(ctx, &ledgerv1.ListTransactionsRequest{UserId: 2})
	require.NoError(t, err)
	assert.Empty(t, t2.GetTransactions())
	csv2, err := client.ExportTransactionsCSV(ctx, &ledgerv1.ExportTransactionsCSVRequest{UserId: 2})
	require.NoError(t, err)
	assert.NotContains(t, string(csv2.GetData()), "food")

	// у пользователя 2 нет лимита: трата 500 проходит и не задевает бюджет пользователя 1
	_, err = client.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{UserId: 2, Transaction: &ledgerv1.Transaction{Amount: 500, Category: "food", Date: "2026-10-02"}})
	require.NoError(t, err)
	_, err = client.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{UserId: 1, Transaction: &ledgerv1.Transaction{Amount: 10, Category: "food", Date: "2026-10-03"}})
	require.NoError(t, err)
	_, err = client.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{UserId: 1, Transaction: &ledgerv1.Transaction{Amount: 1, Category: "food", Date: "2026-10-03"}})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	rep1, err := client.GetReportSummary(ctx, &ledgerv1.GetReportSummaryRequest{UserId: 1, From: "2026-10-01", To: "2026-10-31"})
	require.NoError(t, err)
	assert.InDelta(t, 100.0, rep1.GetTotal(), 1e-9)
	rep2, err := client.GetReportSummary(ctx, &ledgerv1.GetReportSummaryRequest{UserId: 2, From: "2026-10-01", To: "2026-10-31"})
	require.NoError(t, err)
	assert.InDelta(t, 500.0, rep2.GetTotal(), 1e-9)
}

// TestUserIDCheckedFirst: при user_id=0 поле user_id сообщается раньше прочих ошибок запроса (неверная дата, лимит пакета).
func TestUserIDCheckedFirst(t *testing.T) {
	client, _ := startServer(t, newMemoryService())
	ctx := context.Background()
	field := func(err error) string {
		st, _ := status.FromError(err)
		for _, d := range st.Details() {
			if br, ok := d.(*errdetails.BadRequest); ok {
				return br.GetFieldViolations()[0].GetField()
			}
		}
		return ""
	}
	_, err := client.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{Transaction: &ledgerv1.Transaction{Amount: 1, Category: "x", Date: "bad"}})
	assert.Equal(t, "user_id", field(err))
	_, err = client.GetReportSummary(ctx, &ledgerv1.GetReportSummaryRequest{From: "bad", To: "bad"})
	assert.Equal(t, "user_id", field(err))
	_, err = client.ImportTransactions(ctx, &ledgerv1.ImportTransactionsRequest{Transactions: make([]*ledgerv1.Transaction, domain.MaxImportItems+1)})
	assert.Equal(t, "user_id", field(err))
}
