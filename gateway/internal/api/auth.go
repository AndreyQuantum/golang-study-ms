package api

import (
	"context"
	"errors"
	"log"
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1"
)

// authHandler - публичные POST /api/auth/register и /api/auth/login: строгий разбор JSON и вызов gRPC AuthService.
// Валидацию email и пароля делает сервис Auth; gateway передаёт поля как есть и переводит коды gRPC в HTTP.
type authHandler struct {
	client authv1.AuthServiceClient
}

func (h *authHandler) register(w http.ResponseWriter, r *http.Request) {
	var req CredentialsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	resp, err := h.client.Register(r.Context(), &authv1.RegisterRequest{Email: req.Email, Password: req.Password})
	if err == nil && resp == nil {
		err = errors.New("empty response")
	}
	if err != nil {
		writeAuthError(w, r, "auth register", err)
		return
	}
	writeJSON(w, http.StatusCreated, UserResponse{ID: resp.GetUserId(), Email: resp.GetEmail()})
}

func (h *authHandler) login(w http.ResponseWriter, r *http.Request) {
	var req CredentialsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	resp, err := h.client.Login(r.Context(), &authv1.LoginRequest{Email: req.Email, Password: req.Password})
	if err == nil && resp == nil {
		err = errors.New("empty response")
	}
	if err != nil {
		writeAuthError(w, r, "auth login", err)
		return
	}
	writeJSON(w, http.StatusOK, TokenResponse{
		AccessToken: resp.GetAccessToken(),
		TokenType:   resp.GetTokenType(),
		ExpiresIn:   resp.GetExpiresIn(),
	})
}

// writeAuthError переводит ошибку вызова AuthService в HTTP-ответ.
// Порядок как в writeServiceError: сначала ответы сервиса по существу (400, 409, 401), затем таймаут и отмена
// (коды DeadlineExceeded/Canceled, ошибки ctx или уже закончившийся контекст запроса) - 504, затем недоступность
// сервиса - 503, остальное - 500. Тексты 409 и 401 фиксированы; подробности 5xx пишутся только в лог.
func writeAuthError(w http.ResponseWriter, r *http.Request, op string, err error) {
	code := status.Code(err) // для ошибки не из gRPC - codes.Unknown
	switch {
	case code == codes.InvalidArgument:
		writeError(w, http.StatusBadRequest, status.Convert(err).Message())
	case code == codes.AlreadyExists:
		writeError(w, http.StatusConflict, "user already exists")
	case code == codes.Unauthenticated:
		writeError(w, http.StatusUnauthorized, "invalid email or password")
	case code == codes.DeadlineExceeded, code == codes.Canceled,
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled), r.Context().Err() != nil:
		log.Printf("%s: %v", op, err)
		writeError(w, http.StatusGatewayTimeout, "request timeout")
	case code == codes.Unavailable:
		log.Printf("%s: %v", op, err)
		writeError(w, http.StatusServiceUnavailable, "auth service unavailable")
	default:
		log.Printf("%s: %v", op, err)
		writeError(w, http.StatusInternalServerError, "internal server error")
	}
}
