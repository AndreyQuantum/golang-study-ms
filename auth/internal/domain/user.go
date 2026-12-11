package domain

import (
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MinPasswordLen - минимальная длина пароля в символах.
	MinPasswordLen = 8
	// MaxPasswordBytes - bcrypt учитывает только первые 72 байта пароля, длиннее не принимаем.
	MaxPasswordBytes = 72
	// MaxEmailLen - предел длины адреса по RFC 5321.
	MaxEmailLen = 254
)

// User - зарегистрированный пользователь. Email хранится нормализованным (NormalizeEmail).
type User struct {
	ID           int64
	Email        string
	PasswordHash string
	CreatedAt    time.Time
}

// Credentials - email и пароль из запроса регистрации.
type Credentials struct {
	Email    string
	Password string
}

var _ Validatable = Credentials{}

// Validate проверяет сначала email, затем пароль.
func (c Credentials) Validate() error {
	if err := ValidateEmail(c.Email); err != nil {
		return err
	}
	return ValidatePassword(c.Password)
}

// NormalizeEmail приводит адрес к виду, в котором он хранится и сравнивается: без пробелов по краям, в нижнем регистре.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// ValidateEmail принимает только голый адрес вида local@domain (net/mail), без display name и угловых скобок.
func ValidateEmail(email string) error {
	email = strings.TrimSpace(email)
	if email == "" {
		return &ValidationError{Field: "email", Message: "email must not be empty"}
	}
	invalid := &ValidationError{Field: "email", Message: "email is invalid"}
	if len(email) > MaxEmailLen {
		return invalid
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Name != "" || addr.Address != email {
		return invalid
	}
	return nil
}

// ValidatePassword: не короче MinPasswordLen символов и не длиннее MaxPasswordBytes байт.
func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < MinPasswordLen {
		return &ValidationError{Field: "password", Message: "password must be at least 8 characters"}
	}
	if len(password) > MaxPasswordBytes {
		return &ValidationError{Field: "password", Message: "password must be at most 72 bytes"}
	}
	return nil
}
