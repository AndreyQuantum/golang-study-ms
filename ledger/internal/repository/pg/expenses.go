package pg

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

type expenseRepo struct {
	q dbtx
}

func (r *expenseRepo) Add(ctx context.Context, userID int64, t domain.Transaction) (domain.Transaction, error) {
	var description sql.NullString
	if t.Description != "" {
		description = sql.NullString{String: t.Description, Valid: true}
	}
	var id int
	err := r.q.QueryRowContext(ctx,
		`INSERT INTO expenses(user_id, amount, category, description, date) VALUES($1, $2::numeric, $3, $4, $5) RETURNING id`,
		userID, money(t.Amount), t.Category, description, dayUTC(t.Date)).Scan(&id)
	if err != nil {
		return domain.Transaction{}, fmt.Errorf("insert expense: %w", err)
	}
	t.ID = id
	t.UserID = userID
	t.Amount = math.Round(t.Amount*100) / 100
	t.Date = dayUTC(t.Date)
	return t, nil
}

func (r *expenseRepo) List(ctx context.Context, userID int64) ([]domain.Transaction, error) {
	rows, err := r.q.QueryContext(ctx,
		`SELECT id, amount::float8, category, description, date FROM expenses WHERE user_id = $1 ORDER BY date DESC, id DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list transactions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result := []domain.Transaction{}
	for rows.Next() {
		t := domain.Transaction{UserID: userID}
		var description sql.NullString
		if err := rows.Scan(&t.ID, &t.Amount, &t.Category, &description, &t.Date); err != nil {
			return nil, fmt.Errorf("scan transaction: %w", err)
		}
		t.Description = description.String
		t.Date = dayUTC(t.Date)
		result = append(result, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list transactions: %w", err)
	}
	return result, nil
}

func (r *expenseRepo) SumByCategory(ctx context.Context, userID int64, category string) (domain.Money, error) {
	var cents int64
	err := r.q.QueryRowContext(ctx,
		`SELECT (COALESCE(SUM(amount), 0) * 100)::bigint FROM expenses WHERE user_id = $1 AND category = $2`,
		userID, category).Scan(&cents)
	if err != nil {
		return 0, fmt.Errorf("sum expenses: %w", err)
	}
	return domain.Money(cents), nil
}

func (r *expenseRepo) TotalsByCategory(ctx context.Context, userID int64, from, to time.Time) ([]domain.CategoryTotal, error) {
	rows, err := r.q.QueryContext(ctx,
		`SELECT category, SUM(amount)::float8 FROM expenses WHERE user_id = $1 AND date BETWEEN $2 AND $3 GROUP BY category ORDER BY category`,
		userID, dayUTC(from), dayUTC(to))
	if err != nil {
		return nil, fmt.Errorf("report summary: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result := []domain.CategoryTotal{}
	for rows.Next() {
		var c domain.CategoryTotal
		if err := rows.Scan(&c.Category, &c.Total); err != nil {
			return nil, fmt.Errorf("scan report row: %w", err)
		}
		result = append(result, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("report summary: %w", err)
	}
	return result, nil
}

func (r *expenseRepo) Categories(ctx context.Context, userID int64, from, to time.Time) ([]string, error) {
	rows, err := r.q.QueryContext(ctx,
		`SELECT DISTINCT category FROM expenses WHERE user_id = $1 AND date BETWEEN $2 AND $3 ORDER BY category`,
		userID, dayUTC(from), dayUTC(to))
	if err != nil {
		return nil, fmt.Errorf("report categories: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result := []string{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("scan report category: %w", err)
		}
		result = append(result, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("report categories: %w", err)
	}
	return result, nil
}

func (r *expenseRepo) SumByCategoryBetween(ctx context.Context, userID int64, category string, from, to time.Time) (domain.Money, error) {
	var cents int64
	err := r.q.QueryRowContext(ctx,
		`SELECT (COALESCE(SUM(amount), 0) * 100)::bigint FROM expenses WHERE user_id = $1 AND category = $2 AND date BETWEEN $3 AND $4`,
		userID, category, dayUTC(from), dayUTC(to)).Scan(&cents)
	if err != nil {
		return 0, fmt.Errorf("report sum %q: %w", category, err)
	}
	return domain.Money(cents), nil
}
