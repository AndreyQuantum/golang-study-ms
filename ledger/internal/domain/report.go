package domain

// CategoryTotal - сумма расходов категории за период. Budget и PercentOfBudget заданы только у категорий с бюджетом
// (указатели, чтобы процент 0 не пропадал из JSON): Budget - месячный лимит категории x число календарных
// месяцев интервала отчёта, PercentOfBudget - Total/Budget*100, округлённый до 2 знаков.
type CategoryTotal struct {
	Category        string   `json:"category"`
	Total           float64  `json:"total"`
	Budget          *float64 `json:"budget,omitempty"`
	PercentOfBudget *float64 `json:"percent_of_budget,omitempty"`
}

type ReportSummary struct {
	From       string          `json:"from"`
	To         string          `json:"to"`
	Total      float64         `json:"total"`
	Categories []CategoryTotal `json:"categories"`
}
