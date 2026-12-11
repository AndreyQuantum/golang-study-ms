package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/auth/token"
)

// User - пользователь из проверенного JWT: id (claim sub) и email.
type User struct {
	ID    int64
	Email string
}

type userCtxKey struct{}

// UserFromContext возвращает пользователя, которого RequireJWT положил в контекст запроса.
// false - запрос прошёл без проверки токена (публичный маршрут или роутер без WithAuth).
func UserFromContext(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(userCtxKey{}).(User)
	return u, ok
}

// RequireJWT пропускает запрос дальше только с заголовком "Authorization: Bearer <jwt>" (схема без учёта регистра),
// токен которого проходит token.Verify с секретом secret на текущий момент. Проверка локальная, без вызова сервиса Auth.
// Пользователь кладётся в контекст запроса (UserFromContext) и передаётся Logging. Иначе - 401
// {"error":"missing or invalid token"} с заголовком WWW-Authenticate: Bearer; причина отказа наружу не отдаётся.
func RequireJWT(secret []byte) func(http.Handler) http.Handler {
	secret = append([]byte(nil), secret...)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, ok := bearerToken(r.Header.Get("Authorization"))
			if !ok {
				unauthorized(w)
				return
			}
			claims, err := token.Verify(secret, raw, time.Now())
			if err != nil {
				unauthorized(w)
				return
			}
			u := User{ID: claims.UserID, Email: claims.Email}
			setLogUser(r.Context(), u.ID)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userCtxKey{}, u)))
		})
	}
}

// bearerToken достаёт токен из значения заголовка Authorization вида "Bearer <token>".
func bearerToken(header string) (string, bool) {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	raw := strings.TrimSpace(rest)
	return raw, raw != ""
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "missing or invalid token")
}
