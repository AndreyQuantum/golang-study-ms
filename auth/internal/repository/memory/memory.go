// Package memory - реализация domain.UserRepository в памяти.
// Нужна для юнит-тестов сервиса и gRPC-сервера без БД.
package memory

import (
	"context"
	"sync"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/domain"
)

// Store хранит пользователей по нормализованному email под одним mutex.
type Store struct {
	mu     sync.Mutex
	nextID int64
	users  map[string]domain.User
}

var _ domain.UserRepository = (*Store)(nil)

func New() *Store {
	return &Store{users: map[string]domain.User{}}
}

func (s *Store) Create(ctx context.Context, u domain.User) (domain.User, error) {
	if err := ctx.Err(); err != nil {
		return domain.User{}, err
	}
	u.Email = domain.NormalizeEmail(u.Email)

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.users[u.Email]; ok {
		return domain.User{}, domain.ErrUserExists
	}
	s.nextID++
	u.ID = s.nextID
	u.CreatedAt = time.Now().UTC()
	s.users[u.Email] = u
	return u, nil
}

func (s *Store) GetByEmail(ctx context.Context, email string) (domain.User, error) {
	if err := ctx.Err(); err != nil {
		return domain.User{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[domain.NormalizeEmail(email)]
	if !ok {
		return domain.User{}, domain.ErrNotFound
	}
	return u, nil
}
