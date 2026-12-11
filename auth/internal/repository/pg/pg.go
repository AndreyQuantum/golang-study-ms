// Package pg - реализация domain.UserRepository на PostgreSQL.
// Здесь только SQL: никакой бизнес-логики и gRPC.
package pg

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/domain"
)

// uniqueViolation - SQLSTATE нарушения уникальности.
const uniqueViolation = "23505"

// Users - репозиторий пользователей поверх пула соединений.
type Users struct {
	db *sql.DB
}

var _ domain.UserRepository = (*Users)(nil)

func New(db *sql.DB) *Users {
	return &Users{db: db}
}

// Create вставляет пользователя с нормализованным email. Уникальность обеспечивает UNIQUE(email):
// параллельные регистрации одного адреса не проходят обе, вторая получает domain.ErrUserExists.
func (r *Users) Create(ctx context.Context, u domain.User) (domain.User, error) {
	u.Email = domain.NormalizeEmail(u.Email)
	err := r.db.QueryRowContext(ctx,
		`INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING id, created_at`,
		u.Email, u.PasswordHash,
	).Scan(&u.ID, &u.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
			return domain.User{}, domain.ErrUserExists
		}
		return domain.User{}, fmt.Errorf("insert user: %w", err)
	}
	return u, nil
}

func (r *Users) GetByEmail(ctx context.Context, email string) (domain.User, error) {
	var u domain.User
	err := r.db.QueryRowContext(ctx,
		`SELECT id, email, password_hash, created_at FROM users WHERE email = $1`,
		domain.NormalizeEmail(email),
	).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("select user: %w", err)
	}
	return u, nil
}
