// Package grpcserver - реализация ledgerv1.LedgerServiceServer поверх service.Service: перевод запросов gRPC в вызовы
// сервиса и ошибок сервиса в коды gRPC, плюс сборка gRPC-сервера с health и reflection (serve.go).
//
// Ошибки: *domain.ValidationError - INVALID_ARGUMENT (сообщение = текст ошибки, поле - в деталях google.rpc.BadRequest),
// ErrBudgetExceeded - FAILED_PRECONDITION "budget exceeded", истёкший дедлайн и отмена - DEADLINE_EXCEEDED и CANCELED,
// прочее - INTERNAL "internal error" (подробности - в лог).
//
// Импорт (JSON и CSV) поддерживает мягкий дедлайн soft_timeout_ms: сервер оборачивает ctx этим таймаутом, и если импорт
// прерван им (или отменой), возвращает обычный ответ с частичной сводкой и interrupted = true. Так клиент получает сводку
// до того, как истечёт его собственный дедлайн, после которого ответ до него бы уже не дошёл.
package grpcserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/grpcconv"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
)

// Причины прерывания импорта в ImportSummary.reason.
const (
	ReasonDeadlineExceeded = "deadline exceeded"
	ReasonCanceled         = "canceled"
)

type Server struct {
	ledgerv1.UnimplementedLedgerServiceServer
	svc  service.Service
	logf func(format string, args ...any)
}

var _ ledgerv1.LedgerServiceServer = (*Server)(nil)

func New(svc service.Service) *Server {
	return &Server{svc: svc, logf: log.Printf}
}

func (s *Server) SetBudget(ctx context.Context, req *ledgerv1.SetBudgetRequest) (*ledgerv1.SetBudgetResponse, error) {
	if err := s.svc.SetBudget(ctx, req.GetUserId(), grpcconv.BudgetFromProto(req.GetBudget())); err != nil {
		return nil, s.toStatus(ctx, "SetBudget", err)
	}
	return &ledgerv1.SetBudgetResponse{}, nil
}

func (s *Server) ListBudgets(ctx context.Context, req *ledgerv1.ListBudgetsRequest) (*ledgerv1.ListBudgetsResponse, error) {
	budgets, err := s.svc.ListBudgets(ctx, req.GetUserId())
	if err != nil {
		return nil, s.toStatus(ctx, "ListBudgets", err)
	}
	out := make([]*ledgerv1.Budget, len(budgets))
	for i, b := range budgets {
		out[i] = grpcconv.BudgetToProto(b)
	}
	return &ledgerv1.ListBudgetsResponse{Budgets: out}, nil
}

func (s *Server) AddTransaction(ctx context.Context, req *ledgerv1.AddTransactionRequest) (*ledgerv1.AddTransactionResponse, error) {
	if err := domain.ValidateUserID(req.GetUserId()); err != nil {
		return nil, s.toStatus(ctx, "AddTransaction", err)
	}
	tx, err := grpcconv.TransactionFromProto(req.GetTransaction())
	if err != nil {
		return nil, s.toStatus(ctx, "AddTransaction", err)
	}
	saved, err := s.svc.AddTransaction(ctx, req.GetUserId(), tx)
	if err != nil {
		return nil, s.toStatus(ctx, "AddTransaction", err)
	}
	return &ledgerv1.AddTransactionResponse{Transaction: grpcconv.TransactionToProto(saved)}, nil
}

func (s *Server) ListTransactions(ctx context.Context, req *ledgerv1.ListTransactionsRequest) (*ledgerv1.ListTransactionsResponse, error) {
	txs, err := s.svc.ListTransactions(ctx, req.GetUserId())
	if err != nil {
		return nil, s.toStatus(ctx, "ListTransactions", err)
	}
	return &ledgerv1.ListTransactionsResponse{Transactions: grpcconv.TransactionsToProto(txs)}, nil
}

func (s *Server) GetReportSummary(ctx context.Context, req *ledgerv1.GetReportSummaryRequest) (*ledgerv1.GetReportSummaryResponse, error) {
	if err := domain.ValidateUserID(req.GetUserId()); err != nil {
		return nil, s.toStatus(ctx, "GetReportSummary", err)
	}
	from, err := grpcconv.DateFromString("from", req.GetFrom())
	if err != nil {
		return nil, s.toStatus(ctx, "GetReportSummary", err)
	}
	to, err := grpcconv.DateFromString("to", req.GetTo())
	if err != nil {
		return nil, s.toStatus(ctx, "GetReportSummary", err)
	}
	report, err := s.svc.GetReportSummary(ctx, req.GetUserId(), from, to)
	if err != nil {
		return nil, s.toStatus(ctx, "GetReportSummary", err)
	}
	return grpcconv.ReportToProto(report), nil
}

// ImportTransactions: элементы с неверной датой отклоняются здесь же (отказ по элементу, индекс исходный),
// остальные уходят в пул сервиса. Мягкий дедлайн и частичная сводка - см. описание пакета.
func (s *Server) ImportTransactions(ctx context.Context, req *ledgerv1.ImportTransactionsRequest) (*ledgerv1.ImportTransactionsResponse, error) {
	if err := domain.ValidateUserID(req.GetUserId()); err != nil {
		return nil, s.toStatus(ctx, "ImportTransactions", err)
	}
	if n := len(req.GetTransactions()); n > domain.MaxImportItems {
		return nil, s.toStatus(ctx, "ImportTransactions", &domain.ValidationError{Field: "transactions",
			Message: fmt.Sprintf("too many transactions: at most %d per request", domain.MaxImportItems)})
	}
	var (
		convErrs []domain.ImportError
		valid    []domain.Transaction
		origIdx  []int
	)
	for i, p := range req.GetTransactions() {
		tx, err := grpcconv.TransactionFromProto(p)
		if err != nil {
			convErrs = append(convErrs, domain.ImportError{Index: i, Err: err})
			continue
		}
		valid = append(valid, tx)
		origIdx = append(origIdx, i)
	}

	ctx, cancel := withSoftTimeout(ctx, req.GetSoftTimeoutMs())
	defer cancel()
	summary, err := s.svc.ImportTransactions(ctx, req.GetUserId(), valid, int(req.GetWorkers()))

	errs := make([]domain.ImportError, 0, len(convErrs)+len(summary.Errors))
	errs = append(errs, convErrs...)
	for _, e := range summary.Errors {
		if e.Index >= 0 && e.Index < len(origIdx) {
			e.Index = origIdx[e.Index]
		}
		errs = append(errs, e)
	}
	slices.SortFunc(errs, func(a, b domain.ImportError) int { return cmp.Compare(a.Index, b.Index) })
	summary = domain.ImportSummary{Accepted: summary.Accepted, Rejected: len(errs), Errors: errs}

	pb, err := s.importResult(ctx, "ImportTransactions", summary, err)
	if err != nil {
		return nil, err
	}
	return &ledgerv1.ImportTransactionsResponse{Summary: pb}, nil
}

func (s *Server) ExportTransactionsCSV(ctx context.Context, req *ledgerv1.ExportTransactionsCSVRequest) (*ledgerv1.ExportTransactionsCSVResponse, error) {
	data, err := s.svc.ExportTransactionsCSV(ctx, req.GetUserId())
	if err != nil {
		return nil, s.toStatus(ctx, "ExportTransactionsCSV", err)
	}
	return &ledgerv1.ExportTransactionsCSVResponse{Data: data}, nil
}

func (s *Server) ImportTransactionsCSV(ctx context.Context, req *ledgerv1.ImportTransactionsCSVRequest) (*ledgerv1.ImportTransactionsCSVResponse, error) {
	ctx, cancel := withSoftTimeout(ctx, req.GetSoftTimeoutMs())
	defer cancel()
	summary, err := s.svc.ImportTransactionsCSV(ctx, req.GetUserId(), req.GetData(), int(req.GetWorkers()))
	pb, err := s.importResult(ctx, "ImportTransactionsCSV", summary, err)
	if err != nil {
		return nil, err
	}
	return &ledgerv1.ImportTransactionsCSVResponse{Summary: pb}, nil
}

// withSoftTimeout оборачивает ctx мягким дедлайном импорта; ms <= 0 - без него.
func withSoftTimeout(ctx context.Context, ms int64) (context.Context, context.CancelFunc) {
	if ms <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
}

// importResult: успешный импорт и импорт, прерванный дедлайном или отменой, - сводка (во втором случае с interrupted);
// прочие ошибки (workers, лимит элементов, ошибки файла CSV) - статус gRPC.
func (s *Server) importResult(ctx context.Context, op string, summary domain.ImportSummary, err error) (*ledgerv1.ImportSummary, error) {
	if err == nil {
		return grpcconv.SummaryToProto(summary, s.logf), nil
	}
	reason, interrupted := interruption(ctx, err)
	if !interrupted {
		return nil, s.toStatus(ctx, op, err)
	}
	s.logf("ledger: %s: %v", op, err)
	pb := grpcconv.SummaryToProto(summary, s.logf)
	pb.Interrupted, pb.Reason = true, reason
	return pb, nil
}

// interruption: импорт прерван дедлайном или отменой (ошибки предметной области приоритетнее, как в toStatus).
func interruption(ctx context.Context, err error) (string, bool) {
	if isDomainError(err) {
		return "", false
	}
	cause := ctx.Err()
	if cause == nil {
		cause = err
	}
	switch {
	case errors.Is(cause, context.DeadlineExceeded):
		return ReasonDeadlineExceeded, true
	case errors.Is(cause, context.Canceled):
		return ReasonCanceled, true
	}
	return "", false
}

func isDomainError(err error) bool {
	var ve *domain.ValidationError
	return errors.Is(err, domain.ErrBudgetExceeded) || errors.As(err, &ve)
}

// toStatus переводит ошибку сервиса в статус gRPC. Ошибки предметной области приоритетнее ошибок контекста;
// если ошибка не оборачивает ctx.Err(), но ctx уже закончился, решает состояние ctx.
func (s *Server) toStatus(ctx context.Context, op string, err error) error {
	var ve *domain.ValidationError
	switch {
	case errors.As(err, &ve):
		st := status.New(codes.InvalidArgument, ve.Message)
		if withDetails, derr := st.WithDetails(&errdetails.BadRequest{FieldViolations: []*errdetails.BadRequest_FieldViolation{
			{Field: ve.Field, Description: ve.Message},
		}}); derr == nil {
			st = withDetails
		}
		return st.Err()
	case errors.Is(err, domain.ErrBudgetExceeded):
		return status.Error(codes.FailedPrecondition, domain.ErrBudgetExceeded.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, context.DeadlineExceeded.Error())
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, context.Canceled.Error())
	case ctx.Err() != nil:
		s.logf("ledger: %s: %v (context: %v)", op, err, ctx.Err())
		return s.toStatus(ctx, op, ctx.Err())
	default:
		s.logf("ledger: %s: internal error: %v", op, err)
		return status.Error(codes.Internal, "internal error")
	}
}
