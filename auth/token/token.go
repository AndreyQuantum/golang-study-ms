// Package token - выпуск и проверка JWT сервиса Auth.
//
// Токен подписывается HS256 общим секретом (JWT_SECRET) и содержит claims sub (id пользователя строкой),
// email, iat, exp и iss "cashapp-auth". Пакет публичный: Gateway проверяет токены локально функцией Verify
// тем же секретом, не обращаясь к сервису Auth.
package token

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// IssuerName - значение claim iss во всех токенах сервиса.
const IssuerName = "cashapp-auth"

var (
	// ErrInvalidToken оборачивает любую ошибку проверки токена.
	ErrInvalidToken = errors.New("invalid token")
	// ErrExpired - срок токена истёк; такая ошибка также errors.Is(err, ErrInvalidToken).
	ErrExpired = errors.New("token expired")
)

// Claims - проверенные данные токена.
type Claims struct {
	UserID    int64
	Email     string
	IssuedAt  time.Time
	ExpiresAt time.Time
}

type jwtClaims struct {
	Email string `json:"email,omitempty"`
	jwt.RegisteredClaims
}

// Issuer выпускает токены. Безопасен для одновременного использования.
type Issuer struct {
	secret []byte
	ttl    time.Duration
	now    func() time.Time
}

// Option настраивает Issuer.
type Option func(*Issuer)

// WithNow подменяет источник текущего времени (для тестов).
func WithNow(now func() time.Time) Option {
	return func(i *Issuer) { i.now = now }
}

// NewIssuer создаёт Issuer. Секрет не должен быть пустым, ttl - положительным.
func NewIssuer(secret []byte, ttl time.Duration, opts ...Option) (*Issuer, error) {
	if len(secret) == 0 {
		return nil, errors.New("token: empty secret")
	}
	if ttl <= 0 {
		return nil, fmt.Errorf("token: ttl must be positive, got %s", ttl)
	}
	i := &Issuer{secret: append([]byte(nil), secret...), ttl: ttl, now: time.Now}
	for _, opt := range opts {
		opt(i)
	}
	return i, nil
}

// TTL - время жизни выпускаемых токенов.
func (i *Issuer) TTL() time.Duration { return i.ttl }

// Issue выпускает токен для пользователя и возвращает его вместе с claims (время с точностью до секунды, UTC).
func (i *Issuer) Issue(userID int64, email string) (string, Claims, error) {
	if userID <= 0 {
		return "", Claims{}, fmt.Errorf("token: user id must be positive, got %d", userID)
	}
	now := i.now().UTC().Truncate(time.Second)
	claims := Claims{UserID: userID, Email: email, IssuedAt: now, ExpiresAt: now.Add(i.ttl)}
	jc := jwtClaims{
		Email: email,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    IssuerName,
			Subject:   strconv.FormatInt(userID, 10),
			IssuedAt:  jwt.NewNumericDate(claims.IssuedAt),
			ExpiresAt: jwt.NewNumericDate(claims.ExpiresAt),
		},
	}
	raw, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jc).SignedString(i.secret)
	if err != nil {
		return "", Claims{}, fmt.Errorf("token: sign: %w", err)
	}
	return raw, claims, nil
}

// Verify проверяет токен секретом Issuer на текущий момент его часов.
func (i *Issuer) Verify(raw string) (Claims, error) {
	return Verify(i.secret, raw, i.now())
}

// Verify проверяет подпись (строго HS256: none и другие алгоритмы отклоняются), обязательные exp и iss,
// iat не из будущего и sub - положительное целое. now - момент проверки (обычно time.Now()).
// Любая ошибка оборачивает ErrInvalidToken, просроченный токен - ещё и ErrExpired.
func Verify(secret []byte, raw string, now time.Time) (Claims, error) {
	if len(secret) == 0 {
		return Claims{}, fmt.Errorf("%w: empty secret", ErrInvalidToken)
	}
	var jc jwtClaims
	_, err := jwt.ParseWithClaims(raw, &jc,
		func(t *jwt.Token) (any, error) {
			if t.Method != jwt.SigningMethodHS256 {
				return nil, fmt.Errorf("unexpected signing method %v", t.Header["alg"])
			}
			return secret, nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(IssuerName),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(func() time.Time { return now }),
	)
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return Claims{}, fmt.Errorf("%w: %w", ErrInvalidToken, ErrExpired)
		}
		return Claims{}, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	userID, err := strconv.ParseInt(jc.Subject, 10, 64)
	if err != nil || userID <= 0 {
		return Claims{}, fmt.Errorf("%w: bad subject %q", ErrInvalidToken, jc.Subject)
	}
	c := Claims{UserID: userID, Email: jc.Email, ExpiresAt: jc.ExpiresAt.UTC()}
	if jc.IssuedAt != nil {
		c.IssuedAt = jc.IssuedAt.UTC()
	}
	return c, nil
}
