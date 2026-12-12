package service

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

// ExportTransactionsCSV отдаёт все транзакции в CSV (domain.FormatTransactionsCSV) в порядке ListTransactions.
func (s *service) ExportTransactionsCSV(ctx context.Context, userID int64) ([]byte, error) {
	txs, err := s.ListTransactions(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("export csv: %w", err)
	}
	return domain.FormatTransactionsCSV(txs)
}

// ImportTransactionsCSV импортирует транзакции из CSV.
//
// workers проверяется так же, как в ImportTransactions, затем файл разбирается domain.ParseTransactionsCSV: ошибка файла
// (пустой, нет обязательной колонки, больше domain.MaxImportItems строк данных, синтаксис CSV) возвращается как
// *domain.ValidationError с Field "file", хранилище не трогается. Строки с ошибками разбора и валидации сразу идут в
// сводку, остальные отправляются в пул ImportTransactions (правило бюджета, конкурентная вставка), а индексы его ошибок
// переводятся обратно в номера строк файла. В итоговой сводке ImportError.Index - номер строки файла, Errors отсортированы
// по нему, Rejected == len(Errors). При отмене ctx - частичная сводка (ошибки разбора в ней есть) и ошибка, оборачивающая
// ctx.Err(), как у ImportTransactions.
func (s *service) ImportTransactionsCSV(ctx context.Context, userID int64, data []byte, workers int) (domain.ImportSummary, error) {
	empty := domain.ImportSummary{Errors: []domain.ImportError{}}
	if err := domain.ValidateUserID(userID); err != nil {
		return empty, err
	}
	if err := validateWorkers(workers); err != nil {
		return empty, err
	}
	rows, parseErrs, err := domain.ParseTransactionsCSV(data)
	if err != nil {
		return empty, err
	}

	txs := make([]domain.Transaction, len(rows))
	for i, r := range rows {
		txs[i] = r.Tx
	}
	pooled, importErr := s.ImportTransactions(ctx, userID, txs, workers)

	errs := make([]domain.ImportError, 0, len(parseErrs)+len(pooled.Errors))
	errs = append(errs, parseErrs...)
	for _, e := range pooled.Errors {
		errs = append(errs, domain.ImportError{Index: rows[e.Index].Line, Err: e.Err})
	}
	slices.SortFunc(errs, func(a, b domain.ImportError) int { return cmp.Compare(a.Index, b.Index) })
	summary := domain.ImportSummary{Accepted: pooled.Accepted, Rejected: len(errs), Errors: errs}
	if importErr != nil {
		return summary, fmt.Errorf("csv import: %w", importErr)
	}
	return summary, nil
}
