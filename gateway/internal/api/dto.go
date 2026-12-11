package api

import (
	"strings"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
)

const dateLayout = "2006-01-02"

type CreateTransactionRequest struct {
	Amount      float64 `json:"amount"`
	Category    string  `json:"category"`
	Description string  `json:"description"`
	Date        string  `json:"date"`
}

type TransactionResponse struct {
	ID          int     `json:"id"`
	Amount      float64 `json:"amount"`
	Category    string  `json:"category"`
	Description string  `json:"description"`
	Date        string  `json:"date"`
}

type CreateBudgetRequest struct {
	Category string  `json:"category"`
	Limit    float64 `json:"limit"`
}

type BudgetResponse struct {
	Category string  `json:"category"`
	Limit    float64 `json:"limit"`
}

type ErrorResponse struct {
	Error string `json:"error"`
}

func (r CreateTransactionRequest) ToDomain() (ledger.Transaction, error) {
	var date time.Time
	if r.Date != "" {
		parsed, err := time.Parse(dateLayout, r.Date)
		if err != nil {
			return ledger.Transaction{}, &ledger.ValidationError{Field: "date", Message: "date must be in YYYY-MM-DD format"}
		}
		date = parsed
	}
	return ledger.Transaction{
		Amount:      r.Amount,
		Category:    strings.TrimSpace(r.Category),
		Description: r.Description,
		Date:        date,
	}, nil
}

func NewTransactionResponse(t ledger.Transaction) TransactionResponse {
	return TransactionResponse{
		ID:          t.ID,
		Amount:      t.Amount,
		Category:    t.Category,
		Description: t.Description,
		Date:        t.Date.Format(dateLayout),
	}
}

func NewTransactionResponses(txs []ledger.Transaction) []TransactionResponse {
	result := make([]TransactionResponse, 0, len(txs))
	for _, t := range txs {
		result = append(result, NewTransactionResponse(t))
	}
	return result
}

func (r CreateBudgetRequest) ToDomain() ledger.Budget {
	return ledger.Budget{Category: strings.TrimSpace(r.Category), Limit: r.Limit}
}

func NewBudgetResponse(b ledger.Budget) BudgetResponse {
	return BudgetResponse{Category: b.Category, Limit: b.Limit}
}

func NewBudgetResponses(budgets []ledger.Budget) []BudgetResponse {
	result := make([]BudgetResponse, 0, len(budgets))
	for _, b := range budgets {
		result = append(result, NewBudgetResponse(b))
	}
	return result
}

// CategoryTotalResponse - строка отчёта. Budget и PercentOfBudget - указатели: поля есть только у категорий с бюджетом,
// а 0 (бюджет без расходов) не должен пропадать из JSON, как было бы с omitempty у float64.
type CategoryTotalResponse struct {
	Category        string   `json:"category"`
	Total           float64  `json:"total"`
	Budget          *float64 `json:"budget,omitempty"`
	PercentOfBudget *float64 `json:"percent_of_budget,omitempty"`
}

type ReportSummaryResponse struct {
	From       string                  `json:"from"`
	To         string                  `json:"to"`
	Total      float64                 `json:"total"`
	Categories []CategoryTotalResponse `json:"categories"`
}

func NewReportSummaryResponse(r ledger.ReportSummary) ReportSummaryResponse {
	categories := make([]CategoryTotalResponse, 0, len(r.Categories))
	for _, c := range r.Categories {
		categories = append(categories, CategoryTotalResponse{
			Category:        c.Category,
			Total:           c.Total,
			Budget:          copyFloat(c.Budget),
			PercentOfBudget: copyFloat(c.PercentOfBudget),
		})
	}
	return ReportSummaryResponse{From: r.From, To: r.To, Total: r.Total, Categories: categories}
}

// copyFloat копирует значение по указателю, чтобы DTO не делил память с результатом сервиса (тот может лежать в кеше).
func copyFloat(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// ImportItemError - отказ по одному элементу пакетного импорта; Index - позиция в исходном массиве запроса.
type ImportItemError struct {
	Index int    `json:"index"`
	Error string `json:"error"`
}

// BulkImportResponse - ответ POST /api/transactions/bulk. Errors всегда массив, не null.
type BulkImportResponse struct {
	Accepted int               `json:"accepted"`
	Rejected int               `json:"rejected"`
	Errors   []ImportItemError `json:"errors"`
}

// BulkImportTimeoutResponse - тело 504 при таймауте или отмене: поле error общее с остальными ответами, плюс частичная сводка.
type BulkImportTimeoutResponse struct {
	Error string `json:"error"`
	BulkImportResponse
}

// CSVLineError - отказ по одной строке CSV-импорта; Line - номер строки файла (заголовок - 1, первая строка данных - 2).
type CSVLineError struct {
	Line  int    `json:"line"`
	Error string `json:"error"`
}

// CSVImportResponse - ответ POST /api/transactions/import. Errors всегда массив, не null.
type CSVImportResponse struct {
	Accepted int            `json:"accepted"`
	Rejected int            `json:"rejected"`
	Errors   []CSVLineError `json:"errors"`
}

// CSVImportTimeoutResponse - тело 504 CSV-импорта: error плюс частичная сводка, как BulkImportTimeoutResponse.
type CSVImportTimeoutResponse struct {
	Error string `json:"error"`
	CSVImportResponse
}

// CredentialsRequest - тело POST /api/auth/register и /api/auth/login.
type CredentialsRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// UserResponse - ответ 201 POST /api/auth/register.
type UserResponse struct {
	ID    int64  `json:"id"`
	Email string `json:"email"`
}

// TokenResponse - ответ 200 POST /api/auth/login; ExpiresIn - срок жизни токена в секундах.
type TokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
}
