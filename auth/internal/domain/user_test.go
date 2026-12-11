package domain

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeEmail(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"already normal", "a@b.c", "a@b.c"},
		{"upper case", "Alice@Example.COM", "alice@example.com"},
		{"spaces around", "  a@b.c\t\n", "a@b.c"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizeEmail(tt.in))
		})
	}
}

func TestValidateEmail(t *testing.T) {
	tests := []struct {
		name    string
		email   string
		wantMsg string
	}{
		{"simple", "a@b.c", ""},
		{"with plus and dots", "first.last+tag@mail.example.org", ""},
		{"spaces around are trimmed", "  a@b.c ", ""},
		{"empty", "", "email must not be empty"},
		{"only spaces", "   ", "email must not be empty"},
		{"no at", "abc", "email is invalid"},
		{"no local part", "@b.c", "email is invalid"},
		{"no domain", "a@", "email is invalid"},
		{"display name", "Alice <a@b.c>", "email is invalid"},
		{"angle brackets", "<a@b.c>", "email is invalid"},
		{"two addresses", "a@b.c, d@e.f", "email is invalid"},
		{"space inside", "a b@c.d", "email is invalid"},
		{"too long", strings.Repeat("a", 250) + "@b.cd", "email is invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateEmail(tt.email)
			if tt.wantMsg == "" {
				assert.NoError(t, err)
				return
			}
			var ve *ValidationError
			require.True(t, errors.As(err, &ve), "want *ValidationError, got %v", err)
			assert.Equal(t, "email", ve.Field)
			assert.Equal(t, tt.wantMsg, ve.Message)
			assert.Equal(t, tt.wantMsg, err.Error())
		})
	}
}

func TestValidatePassword(t *testing.T) {
	tests := []struct {
		name     string
		password string
		wantMsg  string
	}{
		{"exactly 8", "secret12", ""},
		{"long enough", "secret123", ""},
		{"72 bytes", strings.Repeat("x", 72), ""},
		{"8 runes of cyrillic", "пароль12", ""},
		{"empty", "", "password must be at least 8 characters"},
		{"7 chars", "secret1", "password must be at least 8 characters"},
		{"73 bytes", strings.Repeat("x", 73), "password must be at most 72 bytes"},
		{"37 cyrillic runes is 74 bytes", strings.Repeat("п", 37), "password must be at most 72 bytes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidatePassword(tt.password)
			if tt.wantMsg == "" {
				assert.NoError(t, err)
				return
			}
			var ve *ValidationError
			require.True(t, errors.As(err, &ve), "want *ValidationError, got %v", err)
			assert.Equal(t, "password", ve.Field)
			assert.Equal(t, tt.wantMsg, ve.Message)
		})
	}
}

func TestCredentialsValidate(t *testing.T) {
	tests := []struct {
		name      string
		creds     Credentials
		wantField string
	}{
		{"valid", Credentials{Email: "a@b.c", Password: "secret123"}, ""},
		{"bad email checked first", Credentials{Email: "bad", Password: "x"}, "email"},
		{"bad password", Credentials{Email: "a@b.c", Password: "short"}, "password"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckValid(tt.creds)
			if tt.wantField == "" {
				assert.NoError(t, err)
				return
			}
			var ve *ValidationError
			require.True(t, errors.As(err, &ve))
			assert.Equal(t, tt.wantField, ve.Field)
		})
	}
}

func TestErrorsAreDistinct(t *testing.T) {
	all := []error{ErrUserExists, ErrInvalidCredentials, ErrNotFound, ErrInvalidToken}
	for i, a := range all {
		for j, b := range all {
			if i != j {
				assert.NotErrorIs(t, a, b)
			}
		}
	}
	assert.Equal(t, "user already exists", ErrUserExists.Error())
	assert.Equal(t, "invalid email or password", ErrInvalidCredentials.Error())
	assert.Equal(t, "invalid token", ErrInvalidToken.Error())
}
