// Package ledgerclient - клиент gRPC-сервиса Ledger (ledger.v1.LedgerService), реализующий ledger.Service.
//
// Gateway работает с интерфейсом ledger.Service и не знает, где живёт сервис: в том же процессе (ledgerapp.New,
// ledgertest.NewInMemory) или за gRPC (ledgerclient.New). Поэтому адаптер возвращает те же ошибки, что и сервис в процессе:
//
//   - INVALID_ARGUMENT    - *ledger.ValidationError с полем из деталей google.rpc.BadRequest и тем же текстом;
//   - FAILED_PRECONDITION - ledger.ErrBudgetExceeded;
//   - DEADLINE_EXCEEDED, CANCELED (и любой сбой при уже закончившемся ctx) - ошибка, оборачивающая context.DeadlineExceeded
//     или context.Canceled;
//   - UNAVAILABLE         - ошибка, оборачивающая ErrUnavailable (и исходный статус: status.Code(err) == codes.Unavailable);
//   - RESOURCE_EXHAUSTED  - ошибка, оборачивающая ErrMessageTooLarge (сообщение больше лимита gRPC на любой из сторон);
//   - прочее              - ошибка с исходным статусом gRPC (INTERNAL - "internal error").
//
// Импорт (ImportTransactions, ImportTransactionsCSV) при таймауте возвращает частичную сводку, как сервис в процессе:
// в запрос уходит мягкий дедлайн soft_timeout_ms - оставшееся время ctx минус 10% (не меньше 20ms). Сервер прерывает
// импорт по нему и успевает прислать сводку обработанного с interrupted = true, а клиент возвращает её вместе с ошибкой,
// оборачивающей context.DeadlineExceeded (или context.Canceled).
package ledgerclient

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/grpcconv"
)

// ErrUnavailable - сервис ledger недоступен (gRPC UNAVAILABLE: не запущен, не принимает соединения, перезапускается).
var ErrUnavailable = errors.New("ledger service unavailable")

// ErrMessageTooLarge - сообщение gRPC превысило лимит размера (RESOURCE_EXHAUSTED): ответ ledger не поместился в
// MaxCallRecvMsgSize клиента или запрос - в лимит приёма сервера.
var ErrMessageTooLarge = errors.New("ledger message too large")

const (
	// softTimeoutShare - какая доля оставшегося времени отдаётся импорту на сервере (остальное - запас на ответ).
	softTimeoutShare = 0.9
	// minSoftTimeout - нижняя граница мягкого дедлайна.
	minSoftTimeout = 20 * time.Millisecond
)

type client struct {
	c ledgerv1.LedgerServiceClient
}

var _ ledger.Service = (*client)(nil)

// New возвращает ledger.Service поверх соединения gRPC с сервисом Ledger (grpc.NewClient или bufconn в тестах).
func New(conn grpc.ClientConnInterface) ledger.Service {
	return &client{c: ledgerv1.NewLedgerServiceClient(conn)}
}

func (c *client) SetBudget(ctx context.Context, userID int64, b ledger.Budget) error {
	if _, err := c.c.SetBudget(ctx, &ledgerv1.SetBudgetRequest{UserId: userID, Budget: grpcconv.BudgetToProto(b)}); err != nil {
		return fromStatus(ctx, err)
	}
	return nil
}

func (c *client) ListBudgets(ctx context.Context, userID int64) ([]ledger.Budget, error) {
	resp, err := c.c.ListBudgets(ctx, &ledgerv1.ListBudgetsRequest{UserId: userID})
	if err != nil {
		return nil, fromStatus(ctx, err)
	}
	out := make([]ledger.Budget, len(resp.GetBudgets()))
	for i, b := range resp.GetBudgets() {
		out[i] = grpcconv.BudgetFromProto(b)
		out[i].UserID = userID // как у сервиса в процессе: владелец заполнен
	}
	return out, nil
}

func (c *client) AddTransaction(ctx context.Context, userID int64, tx ledger.Transaction) (ledger.Transaction, error) {
	resp, err := c.c.AddTransaction(ctx, &ledgerv1.AddTransactionRequest{UserId: userID, Transaction: grpcconv.TransactionToProto(tx)})
	if err != nil {
		return ledger.Transaction{}, fromStatus(ctx, err)
	}
	saved, err := grpcconv.TransactionFromProto(resp.GetTransaction())
	if err != nil {
		return ledger.Transaction{}, fmt.Errorf("ledger: bad transaction in response: %v", err)
	}
	saved.UserID = userID
	return saved, nil
}

func (c *client) ListTransactions(ctx context.Context, userID int64) ([]ledger.Transaction, error) {
	resp, err := c.c.ListTransactions(ctx, &ledgerv1.ListTransactionsRequest{UserId: userID})
	if err != nil {
		return nil, fromStatus(ctx, err)
	}
	out := make([]ledger.Transaction, len(resp.GetTransactions()))
	for i, p := range resp.GetTransactions() {
		tx, err := grpcconv.TransactionFromProto(p)
		if err != nil {
			return nil, fmt.Errorf("ledger: bad transaction in response: %v", err)
		}
		tx.UserID = userID
		out[i] = tx
	}
	return out, nil
}

func (c *client) GetReportSummary(ctx context.Context, userID int64, from, to time.Time) (ledger.ReportSummary, error) {
	resp, err := c.c.GetReportSummary(ctx, &ledgerv1.GetReportSummaryRequest{
		UserId: userID,
		From:   grpcconv.DateToString(from),
		To:     grpcconv.DateToString(to),
	})
	if err != nil {
		return ledger.ReportSummary{}, fromStatus(ctx, err)
	}
	return grpcconv.ReportFromProto(resp), nil
}

func (c *client) ImportTransactions(ctx context.Context, userID int64, txs []ledger.Transaction, workers int) (ledger.ImportSummary, error) {
	pbs := make([]*ledgerv1.Transaction, len(txs))
	for i, tx := range txs {
		pbs[i] = grpcconv.TransactionToProto(tx)
	}
	resp, err := c.c.ImportTransactions(ctx, &ledgerv1.ImportTransactionsRequest{
		UserId:        userID,
		Transactions:  pbs,
		Workers:       int32(min(max(workers, -1), ledger.MaxImportWorkers+1)), // вне 1..32 - всё равно отказ сервера
		SoftTimeoutMs: softTimeoutMs(ctx),
	})
	if err != nil {
		return emptySummary(), fromStatus(ctx, err)
	}
	return importResult(resp.GetSummary())
}

func (c *client) ExportTransactionsCSV(ctx context.Context, userID int64) ([]byte, error) {
	resp, err := c.c.ExportTransactionsCSV(ctx, &ledgerv1.ExportTransactionsCSVRequest{UserId: userID})
	if err != nil {
		return nil, fromStatus(ctx, err)
	}
	return resp.GetData(), nil
}

func (c *client) ImportTransactionsCSV(ctx context.Context, userID int64, data []byte, workers int) (ledger.ImportSummary, error) {
	resp, err := c.c.ImportTransactionsCSV(ctx, &ledgerv1.ImportTransactionsCSVRequest{
		UserId:        userID,
		Data:          data,
		Workers:       int32(min(max(workers, -1), ledger.MaxImportWorkers+1)),
		SoftTimeoutMs: softTimeoutMs(ctx),
	})
	if err != nil {
		return emptySummary(), fromStatus(ctx, err)
	}
	return importResult(resp.GetSummary())
}

func emptySummary() ledger.ImportSummary {
	return ledger.ImportSummary{Errors: []ledger.ImportError{}}
}

// importResult: прерванный на сервере импорт - частичная сводка и ошибка с причиной из ответа.
func importResult(pb *ledgerv1.ImportSummary) (ledger.ImportSummary, error) {
	summary := grpcconv.SummaryFromProto(pb)
	if !pb.GetInterrupted() {
		return summary, nil
	}
	cause := context.DeadlineExceeded
	if pb.GetReason() == "canceled" {
		cause = context.Canceled
	}
	return summary, fmt.Errorf("ledger: import interrupted (%s) after %d accepted and %d rejected: %w",
		pb.GetReason(), summary.Accepted, summary.Rejected, cause)
}

// softTimeoutMs - мягкий дедлайн импорта для сервера: 90% оставшегося времени ctx, но не меньше minSoftTimeout;
// без дедлайна у ctx - 0 (без мягкого дедлайна).
func softTimeoutMs(ctx context.Context) int64 {
	dl, ok := ctx.Deadline()
	if !ok {
		return 0
	}
	soft := time.Duration(float64(time.Until(dl)) * softTimeoutShare)
	if soft < minSoftTimeout {
		soft = minSoftTimeout
	}
	return soft.Milliseconds()
}

// fromStatus переводит ошибку вызова gRPC в ошибку, которую вернул бы сервис в процессе (см. описание пакета).
func fromStatus(ctx context.Context, err error) error {
	st, ok := status.FromError(err)
	if !ok {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("ledger: %v: %w", err, ctxErr)
		}
		return fmt.Errorf("ledger: %w", err)
	}
	switch st.Code() {
	case codes.InvalidArgument:
		ve := &ledger.ValidationError{Message: st.Message()}
		for _, d := range st.Details() {
			if br, ok := d.(*errdetails.BadRequest); ok && len(br.GetFieldViolations()) > 0 {
				ve.Field = br.GetFieldViolations()[0].GetField()
			}
		}
		return ve
	case codes.FailedPrecondition:
		return ledger.ErrBudgetExceeded
	case codes.DeadlineExceeded:
		return fmt.Errorf("ledger: %w", context.DeadlineExceeded)
	case codes.Canceled:
		return fmt.Errorf("ledger: %w", context.Canceled)
	case codes.ResourceExhausted:
		return fmt.Errorf("%w: %w", ErrMessageTooLarge, err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("ledger: %v: %w", st.Message(), ctxErr)
	}
	if st.Code() == codes.Unavailable {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return fmt.Errorf("ledger: %w", err)
}
