// Package grpcconv - перевод между доменными типами ledger и сообщениями ledger.v1 (api/ledgerv1).
// Им пользуются обе стороны gRPC: сервер (internal/grpcserver) и публичный клиент (ledgerclient), поэтому
// формат дат, денег и отказов импорта описан в одном месте.
package grpcconv

import (
	"errors"
	"log"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

// internalMessage - что уходит наружу вместо текста неожиданной ошибки.
const internalMessage = "internal error"

// DateToString - дата в формате YYYY-MM-DD, взятая в UTC (как dayUTC в сервисе); нулевая дата - пустая строка.
func DateToString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(domain.DateLayout)
}

// DateFromString разбирает YYYY-MM-DD в полночь UTC. Пустая строка - нулевая дата (её отвергнет валидация сервиса),
// неверный формат - *domain.ValidationError с полем field.
func DateFromString(field, s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(domain.DateLayout, s)
	if err != nil {
		return time.Time{}, &domain.ValidationError{Field: field, Message: field + " must be in YYYY-MM-DD format"}
	}
	return t, nil
}

func TransactionToProto(t domain.Transaction) *ledgerv1.Transaction {
	return &ledgerv1.Transaction{
		Id:          int64(t.ID),
		Amount:      t.Amount,
		Category:    t.Category,
		Description: t.Description,
		Date:        DateToString(t.Date),
	}
}

// TransactionFromProto: nil - нулевая транзакция; неверная дата - *domain.ValidationError.
func TransactionFromProto(p *ledgerv1.Transaction) (domain.Transaction, error) {
	date, err := DateFromString("date", p.GetDate())
	if err != nil {
		return domain.Transaction{}, err
	}
	return domain.Transaction{
		ID:          int(p.GetId()),
		Amount:      p.GetAmount(),
		Category:    p.GetCategory(),
		Description: p.GetDescription(),
		Date:        date,
	}, nil
}

func TransactionsToProto(txs []domain.Transaction) []*ledgerv1.Transaction {
	out := make([]*ledgerv1.Transaction, len(txs))
	for i, t := range txs {
		out[i] = TransactionToProto(t)
	}
	return out
}

func BudgetToProto(b domain.Budget) *ledgerv1.Budget {
	return &ledgerv1.Budget{Category: b.Category, Limit: b.Limit}
}

func BudgetFromProto(p *ledgerv1.Budget) domain.Budget {
	return domain.Budget{Category: p.GetCategory(), Limit: p.GetLimit()}
}

func ReportToProto(r domain.ReportSummary) *ledgerv1.GetReportSummaryResponse {
	cats := make([]*ledgerv1.CategoryTotal, len(r.Categories))
	for i, c := range r.Categories {
		cats[i] = &ledgerv1.CategoryTotal{Category: c.Category, Total: c.Total, Budget: c.Budget, PercentOfBudget: c.PercentOfBudget}
	}
	return &ledgerv1.GetReportSummaryResponse{From: r.From, To: r.To, Total: r.Total, Categories: cats}
}

// ReportFromProto: Categories никогда не nil (в JSON отчёта - [] даже без категорий).
func ReportFromProto(p *ledgerv1.GetReportSummaryResponse) domain.ReportSummary {
	cats := make([]domain.CategoryTotal, len(p.GetCategories()))
	for i, c := range p.GetCategories() {
		cats[i] = domain.CategoryTotal{Category: c.GetCategory(), Total: c.GetTotal(), Budget: c.Budget, PercentOfBudget: c.PercentOfBudget}
	}
	return domain.ReportSummary{From: p.GetFrom(), To: p.GetTo(), Total: p.GetTotal(), Categories: cats}
}

// ImportErrorToProto переводит отказ по элементу импорта. Превышение бюджета и ошибки валидации передаются с видом
// (клиент восстановит errors.Is(ErrBudgetExceeded) и *ValidationError); текст прочих ошибок наружу не уходит:
// он пишется через logf, а клиент получает "internal error".
func ImportErrorToProto(e domain.ImportError, logf func(format string, args ...any)) *ledgerv1.ImportError {
	out := &ledgerv1.ImportError{Index: int64(e.Index)}
	var ve *domain.ValidationError
	switch {
	case errors.Is(e.Err, domain.ErrBudgetExceeded):
		out.Kind, out.Message = ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_BUDGET_EXCEEDED, domain.ErrBudgetExceeded.Error()
	case errors.As(e.Err, &ve):
		out.Kind, out.Field, out.Message = ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_VALIDATION, ve.Field, ve.Message
	default:
		if logf == nil {
			logf = log.Printf
		}
		logf("ledger: import item %d: %v", e.Index, e.Err)
		out.Kind, out.Message = ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_OTHER, internalMessage
	}
	return out
}

// ImportErrorFromProto восстанавливает доменную ошибку по виду отказа.
func ImportErrorFromProto(p *ledgerv1.ImportError) domain.ImportError {
	out := domain.ImportError{Index: int(p.GetIndex())}
	switch p.GetKind() {
	case ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_BUDGET_EXCEEDED:
		out.Err = domain.ErrBudgetExceeded
	case ledgerv1.ImportErrorKind_IMPORT_ERROR_KIND_VALIDATION:
		out.Err = &domain.ValidationError{Field: p.GetField(), Message: p.GetMessage()}
	default:
		out.Err = errors.New(p.GetMessage())
	}
	return out
}

// SummaryToProto - сводка импорта без признака прерывания (его выставляет сервер). logf - для текстов прочих ошибок,
// nil - log.Printf.
func SummaryToProto(s domain.ImportSummary, logf func(format string, args ...any)) *ledgerv1.ImportSummary {
	errs := make([]*ledgerv1.ImportError, len(s.Errors))
	for i, e := range s.Errors {
		errs[i] = ImportErrorToProto(e, logf)
	}
	return &ledgerv1.ImportSummary{Accepted: int64(s.Accepted), Rejected: int64(s.Rejected), Errors: errs}
}

// SummaryFromProto: Errors никогда не nil, как у сервиса.
func SummaryFromProto(p *ledgerv1.ImportSummary) domain.ImportSummary {
	errs := make([]domain.ImportError, len(p.GetErrors()))
	for i, e := range p.GetErrors() {
		errs[i] = ImportErrorFromProto(e)
	}
	return domain.ImportSummary{Accepted: int(p.GetAccepted()), Rejected: int(p.GetRejected()), Errors: errs}
}
