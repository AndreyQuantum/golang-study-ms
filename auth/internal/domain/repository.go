package domain

import "context"

// UserRepository - хранилище пользователей. Email сравнивается без учёта регистра и пробелов по краям:
// реализация сама нормализует его через NormalizeEmail при записи и поиске.
type UserRepository interface {
	// Create сохраняет пользователя (Email, PasswordHash), присваивает ID и CreatedAt.
	// Если пользователь с таким email уже есть - ErrUserExists.
	Create(ctx context.Context, u User) (User, error)
	// GetByEmail возвращает пользователя или ErrNotFound.
	GetByEmail(ctx context.Context, email string) (User, error)
}
