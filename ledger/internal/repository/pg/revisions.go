package pg

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
)

type revisionRepo struct {
	q dbtx
}

// Bump атомарно увеличивает ревизию одним INSERT ... ON CONFLICT: строка пользователя блокируется до конца транзакции.
func (r *revisionRepo) Bump(ctx context.Context, userID int64) error {
	_, err := r.q.ExecContext(ctx,
		`INSERT INTO user_revisions(user_id, revision) VALUES($1, 1)
		 ON CONFLICT (user_id) DO UPDATE SET revision = user_revisions.revision + 1`, userID)
	if err != nil {
		return fmt.Errorf("bump revision: %w", err)
	}
	return nil
}

func (r *revisionRepo) Get(ctx context.Context, userID int64) (int64, error) {
	var rev int64
	err := r.q.QueryRowContext(ctx, `SELECT revision FROM user_revisions WHERE user_id = $1`, userID).Scan(&rev)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("get revision: %w", err)
	}
	return rev, nil
}

var _ domain.RevisionRepository = (*revisionRepo)(nil)
