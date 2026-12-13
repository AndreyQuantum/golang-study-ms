// Package service - бизнес-логика Auth: регистрация, вход и проверка токена.
// Знает только интерфейсы domain и пакет token: ни database/sql, ни pgx, ни gRPC, ни конкретные репозитории.
package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/AndreyQuantum/golang-study-ms/auth/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/auth/token"
)

// TokenType - тип выдаваемого токена для заголовка Authorization.
const TokenType = "Bearer"

// Token - результат успешного входа.
type Token struct {
	AccessToken string
	TokenType   string
	// ExpiresIn - время жизни токена в секундах.
	ExpiresIn int64
	ExpiresAt time.Time
}

type Service interface {
	// Register проверяет email и пароль (*domain.ValidationError), сохраняет пользователя с bcrypt-хешем пароля.
	// Email нормализуется (trim, нижний регистр). Повторная регистрация того же адреса - domain.ErrUserExists.
	Register(ctx context.Context, email, password string) (domain.User, error)
	// Login выдаёт JWT. Неизвестный email, неверный пароль и некорректный ввод дают одну и ту же
	// ошибку domain.ErrInvalidCredentials; ошибки хранилища возвращаются как есть.
	Login(ctx context.Context, email, password string) (Token, error)
	// ValidateToken проверяет JWT; любая проблема с токеном - ошибка, оборачивающая domain.ErrInvalidToken.
	ValidateToken(ctx context.Context, raw string) (token.Claims, error)
}

// Option настраивает сервис.
type Option func(*service)

// WithBcryptCost задаёт стоимость bcrypt (по умолчанию bcrypt.DefaultCost; в тестах - bcrypt.MinCost).
func WithBcryptCost(cost int) Option {
	return func(s *service) { s.cost = cost }
}

type service struct {
	users  domain.UserRepository
	tokens *token.Issuer
	cost   int

	dummyOnce sync.Once
	dummyHash []byte
}

func New(users domain.UserRepository, tokens *token.Issuer, opts ...Option) Service {
	s := &service{users: users, tokens: tokens, cost: bcrypt.DefaultCost}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *service) Register(ctx context.Context, email, password string) (domain.User, error) {
	if err := ctx.Err(); err != nil {
		return domain.User{}, err
	}
	if err := domain.CheckValid(domain.Credentials{Email: email, Password: password}); err != nil {
		return domain.User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.cost)
	if err != nil {
		return domain.User{}, fmt.Errorf("hash password: %w", err)
	}
	// bcrypt не слушает ctx: если клиент ушёл, пока считали хеш, в базу не пишем
	if err := ctx.Err(); err != nil {
		return domain.User{}, err
	}
	u, err := s.users.Create(ctx, domain.User{Email: domain.NormalizeEmail(email), PasswordHash: string(hash)})
	if err != nil {
		if errors.Is(err, domain.ErrUserExists) {
			return domain.User{}, err
		}
		return domain.User{}, fmt.Errorf("create user: %w", err)
	}
	return u, nil
}

func (s *service) Login(ctx context.Context, email, password string) (Token, error) {
	if err := ctx.Err(); err != nil {
		return Token{}, err
	}
	if domain.ValidateEmail(email) != nil || len(password) > domain.MaxPasswordBytes {
		return Token{}, domain.ErrInvalidCredentials
	}
	u, err := s.users.GetByEmail(ctx, email)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		// сравниваем с фиктивным хешем, чтобы время ответа не выдавало, есть ли такой email
		_ = bcrypt.CompareHashAndPassword(s.dummy(), []byte(password))
		return Token{}, domain.ErrInvalidCredentials
	case err != nil:
		return Token{}, fmt.Errorf("get user: %w", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		return Token{}, domain.ErrInvalidCredentials
	}
	raw, claims, err := s.tokens.Issue(u.ID, u.Email)
	if err != nil {
		return Token{}, fmt.Errorf("issue token: %w", err)
	}
	return Token{
		AccessToken: raw,
		TokenType:   TokenType,
		ExpiresIn:   int64(s.tokens.TTL() / time.Second),
		ExpiresAt:   claims.ExpiresAt,
	}, nil
}

func (s *service) ValidateToken(ctx context.Context, raw string) (token.Claims, error) {
	if err := ctx.Err(); err != nil {
		return token.Claims{}, err
	}
	claims, err := s.tokens.Verify(raw)
	if err != nil {
		return token.Claims{}, fmt.Errorf("%w: %w", domain.ErrInvalidToken, err)
	}
	return claims, nil
}

// dummy - bcrypt-хеш фиксированной строки той же стоимости, что и настоящие; считается один раз при первом входе.
func (s *service) dummy() []byte {
	s.dummyOnce.Do(func() {
		h, err := bcrypt.GenerateFromPassword([]byte("dummy password for timing"), s.cost)
		if err == nil {
			s.dummyHash = h
		}
	})
	return s.dummyHash
}
