package api

import (
	"cmp"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
)

const (
	csvContentType        = "text/csv; charset=utf-8"
	csvContentDisposition = `attachment; filename="transactions.csv"`
)

// exportCSV - GET /api/transactions/export.csv: все транзакции в CSV, как их отдал сервис.
// Content-Type выставляется здесь и перекрывает JSON-тип от middleware JSONContentType; ошибки - JSON, как везде.
func (h *Handler) exportCSV(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUser(w, r)
	if !ok {
		return
	}
	data, err := h.svc.ExportTransactionsCSV(r.Context(), userID)
	if err != nil {
		writeServiceError(w, r, "export csv", err)
		return
	}
	w.Header().Set("Content-Type", csvContentType)
	w.Header().Set("Content-Disposition", csvContentDisposition)
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(data); err != nil {
		log.Printf("export csv: write response: %v", err)
	}
}

// importCSV - POST /api/transactions/import?workers=N: тело - CSV-файл до 1 MiB (Content-Type не проверяется).
// Пустое тело, слишком большое тело и неверный workers отклоняются до вызова сервиса; ошибки файла
// (*ledger.ValidationError с Field "file") дают 400 через writeServiceError. Таймаут или отмена - 504 с частичной сводкой.
func (h *Handler) importCSV(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUser(w, r)
	if !ok {
		return
	}
	workers, err := parseWorkers(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		switch {
		case errors.As(err, &mbe):
			writeError(w, http.StatusBadRequest, "request body too large")
		case r.Context().Err() != nil:
			log.Printf("import csv: read body: %v", err)
			writeError(w, http.StatusGatewayTimeout, "request timeout")
		default:
			log.Printf("import csv: read body: %v", err)
			writeError(w, http.StatusBadRequest, "failed to read request body")
		}
		return
	}
	if len(data) == 0 {
		writeError(w, http.StatusBadRequest, "request body must not be empty")
		return
	}

	summary, err := h.svc.ImportTransactionsCSV(r.Context(), userID, data, workers)
	if err != nil {
		if isInterrupted(r, err) {
			log.Printf("import csv: %v", err)
			writeJSON(w, http.StatusGatewayTimeout, CSVImportTimeoutResponse{
				Error:             "request timeout",
				CSVImportResponse: buildCSVImportResponse(summary),
			})
			return
		}
		writeServiceError(w, r, "import csv", err)
		return
	}
	writeJSON(w, http.StatusOK, buildCSVImportResponse(summary))
}

// buildCSVImportResponse переводит сводку ledger (ImportError.Index - номер строки файла) в ответ.
// Тексты ошибок те же, что у bulk; итог отсортирован по line, Errors не nil.
func buildCSVImportResponse(s ledger.ImportSummary) CSVImportResponse {
	errs := make([]CSVLineError, 0, len(s.Errors))
	for _, e := range s.Errors {
		errs = append(errs, CSVLineError{Line: e.Index, Error: itemErrorMessage("csv import: line", e.Index, e.Err)})
	}
	slices.SortStableFunc(errs, func(a, b CSVLineError) int { return cmp.Compare(a.Line, b.Line) })
	return CSVImportResponse{Accepted: s.Accepted, Rejected: s.Rejected, Errors: errs}
}
