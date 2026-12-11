package token_test

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/auth/token"
)

var (
	secret = []byte("0123456789abcdef0123456789abcdef")
	other  = []byte("ffffffffffffffffffffffffffffffff")
	t0     = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
)

func newIssuer(t *testing.T, ttl time.Duration) *token.Issuer {
	t.Helper()
	iss, err := token.NewIssuer(secret, ttl, token.WithNow(func() time.Time { return t0 }))
	require.NoError(t, err)
	return iss
}

// sign подписывает произвольные claims, чтобы собрать токены, которые Issuer не выпускает.
func sign(t *testing.T, method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
	t.Helper()
	raw, err := jwt.NewWithClaims(method, claims).SignedString(key)
	require.NoError(t, err)
	return raw
}

func validClaims() jwt.MapClaims {
	return jwt.MapClaims{
		"sub":   "42",
		"email": "a@b.c",
		"iss":   token.IssuerName,
		"iat":   t0.Unix(),
		"exp":   t0.Add(time.Hour).Unix(),
	}
}

func TestNewIssuerValidation(t *testing.T) {
	tests := []struct {
		name   string
		secret []byte
		ttl    time.Duration
	}{
		{"empty secret", nil, time.Hour},
		{"zero ttl", secret, 0},
		{"negative ttl", secret, -time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := token.NewIssuer(tt.secret, tt.ttl)
			assert.Error(t, err)
		})
	}
}

func TestIssueAndVerify(t *testing.T) {
	iss := newIssuer(t, 24*time.Hour)
	assert.Equal(t, 24*time.Hour, iss.TTL())

	raw, claims, err := iss.Issue(42, "a@b.c")
	require.NoError(t, err)
	want := token.Claims{UserID: 42, Email: "a@b.c", IssuedAt: t0, ExpiresAt: t0.Add(24 * time.Hour)}
	assert.Equal(t, want, claims)

	got, err := token.Verify(secret, raw, t0.Add(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, want, got)

	got, err = iss.Verify(raw)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	// заголовок: HS256 и typ JWT; payload: sub строкой, iss cashapp-auth
	parts := strings.Split(raw, ".")
	require.Len(t, parts, 3)
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	require.NoError(t, err)
	assert.JSONEq(t, `{"alg":"HS256","typ":"JWT"}`, string(header))
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{"sub":"42","email":"a@b.c","iss":"cashapp-auth","iat":1796119200,"exp":1796205600}`, string(payload))
}

func TestIssueRejectsBadInput(t *testing.T) {
	iss := newIssuer(t, time.Hour)
	_, _, err := iss.Issue(0, "a@b.c")
	assert.Error(t, err)
	_, _, err = iss.Issue(-1, "a@b.c")
	assert.Error(t, err)
}

func TestVerifyRejects(t *testing.T) {
	good := validClaims()
	with := func(key string, v any) jwt.MapClaims {
		c := jwt.MapClaims{}
		for k, val := range good {
			c[k] = val
		}
		if v == nil {
			delete(c, key)
		} else {
			c[key] = v
		}
		return c
	}

	issued, _, err := newIssuer(t, time.Hour).Issue(42, "a@b.c")
	require.NoError(t, err)
	unsigned := sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, good)

	tests := []struct {
		name    string
		secret  []byte
		raw     string
		now     time.Time
		expired bool
	}{
		{"expired", secret, issued, t0.Add(2 * time.Hour), true},
		{"exactly at exp", secret, issued, t0.Add(time.Hour), true},
		{"foreign secret", other, issued, t0, false},
		{"empty secret", nil, issued, t0, false},
		{"alg none", secret, unsigned, t0, false},
		{"alg none with empty signature", secret, strings.TrimSuffix(unsigned, ".") + ".", t0, false},
		{"alg HS512", secret, sign(t, jwt.SigningMethodHS512, secret, good), t0, false},
		{"alg HS384", secret, sign(t, jwt.SigningMethodHS384, secret, good), t0, false},
		{"garbage", secret, "not-a-jwt", t0, false},
		{"empty string", secret, "", t0, false},
		{"three garbage parts", secret, "a.b.c", t0, false},
		{"other issuer", secret, sign(t, jwt.SigningMethodHS256, secret, with("iss", "someone-else")), t0, false},
		{"no issuer", secret, sign(t, jwt.SigningMethodHS256, secret, with("iss", nil)), t0, false},
		{"no exp", secret, sign(t, jwt.SigningMethodHS256, secret, with("exp", nil)), t0, false},
		{"issued in the future", secret, sign(t, jwt.SigningMethodHS256, secret, with("iat", t0.Add(time.Hour).Unix())), t0, false},
		{"sub not a number", secret, sign(t, jwt.SigningMethodHS256, secret, with("sub", "alice")), t0, false},
		{"sub zero", secret, sign(t, jwt.SigningMethodHS256, secret, with("sub", "0")), t0, false},
		{"no sub", secret, sign(t, jwt.SigningMethodHS256, secret, with("sub", nil)), t0, false},
		{"tampered payload", secret, tamper(t, issued), t0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := token.Verify(tt.secret, tt.raw, tt.now)
			require.Error(t, err)
			assert.ErrorIs(t, err, token.ErrInvalidToken)
			if tt.expired {
				assert.ErrorIs(t, err, token.ErrExpired)
			} else {
				assert.NotErrorIs(t, err, token.ErrExpired)
			}
		})
	}
}

// tamper меняет sub в payload, не трогая подпись.
func tamper(t *testing.T, raw string) string {
	t.Helper()
	parts := strings.Split(raw, ".")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	parts[1] = base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(payload), `"sub":"42"`, `"sub":"1"`, 1)))
	return strings.Join(parts, ".")
}

func TestVerifyAcceptsTokenWithoutEmail(t *testing.T) {
	raw := sign(t, jwt.SigningMethodHS256, secret, func() jwt.MapClaims { c := validClaims(); delete(c, "email"); return c }())
	got, err := token.Verify(secret, raw, t0)
	require.NoError(t, err)
	assert.Equal(t, int64(42), got.UserID)
	assert.Empty(t, got.Email)
}
