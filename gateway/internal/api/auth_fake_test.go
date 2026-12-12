package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1"
	"github.com/AndreyQuantum/golang-study-ms/auth/token"
	"github.com/AndreyQuantum/golang-study-ms/ledger"
)

// testSecret - секрет JWT в тестах (не короче 32 байт, как требует сервис Auth).
var testSecret = []byte("test-secret-0123456789abcdef-0123456789")

// fakeAuthClient - authv1.AuthServiceClient с настраиваемыми ответами; запоминает запросы и ctx.
type fakeAuthClient struct {
	registerResp *authv1.RegisterResponse
	registerErr  error
	loginResp    *authv1.LoginResponse
	loginErr     error
	wait         bool // блокироваться до отмены ctx и вернуть статус по ctx.Err(), как настоящий клиент gRPC

	mu            sync.Mutex
	calls         int
	validateCalls int
	gotCtx        context.Context
	lastRegister  *authv1.RegisterRequest
	lastLogin     *authv1.LoginRequest
}

var _ authv1.AuthServiceClient = (*fakeAuthClient)(nil)

func (f *fakeAuthClient) record(ctx context.Context) error {
	f.mu.Lock()
	f.calls++
	f.gotCtx = ctx
	wait := f.wait
	f.mu.Unlock()
	if wait {
		<-ctx.Done()
		return status.FromContextError(ctx.Err()).Err()
	}
	return nil
}

func (f *fakeAuthClient) Register(ctx context.Context, in *authv1.RegisterRequest, _ ...grpc.CallOption) (*authv1.RegisterResponse, error) {
	f.mu.Lock()
	f.lastRegister = in
	f.mu.Unlock()
	if err := f.record(ctx); err != nil {
		return nil, err
	}
	if f.registerErr != nil {
		return nil, f.registerErr
	}
	return f.registerResp, nil
}

func (f *fakeAuthClient) Login(ctx context.Context, in *authv1.LoginRequest, _ ...grpc.CallOption) (*authv1.LoginResponse, error) {
	f.mu.Lock()
	f.lastLogin = in
	f.mu.Unlock()
	if err := f.record(ctx); err != nil {
		return nil, err
	}
	if f.loginErr != nil {
		return nil, f.loginErr
	}
	return f.loginResp, nil
}

func (f *fakeAuthClient) ValidateToken(context.Context, *authv1.ValidateTokenRequest, ...grpc.CallOption) (*authv1.ValidateTokenResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.validateCalls++
	return nil, status.Error(codes.Unimplemented, "gateway проверяет токен локально")
}

func (f *fakeAuthClient) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeAuthClient) lastCtx() context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gotCtx
}

// issueToken выпускает токен секретом secret; now - момент выпуска (срок жизни - сутки).
func issueToken(t *testing.T, secret []byte, userID int64, email string, now time.Time) string {
	t.Helper()
	iss, err := token.NewIssuer(secret, 24*time.Hour, token.WithNow(func() time.Time { return now }))
	require.NoError(t, err)
	raw, _, err := iss.Issue(userID, email)
	require.NoError(t, err)
	return raw
}

func validToken(t *testing.T) string {
	t.Helper()
	return issueToken(t, testSecret, 42, "user@example.com", time.Now())
}

func newAuthRouter(svc ledger.Service, client authv1.AuthServiceClient, opts ...RouterOption) http.Handler {
	return NewRouter(svc, append([]RouterOption{WithAuth(client, testSecret)}, opts...)...)
}

// doWith выполняет запрос к handler; authorization - значение заголовка Authorization (пустое - без заголовка).
func doWith(t *testing.T, h http.Handler, method, path, body, authorization string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

var (
	registerOK = authv1.RegisterResponse{UserId: 1, Email: "user@example.com"}
	loginOK    = authv1.LoginResponse{AccessToken: "t", TokenType: "Bearer", ExpiresIn: 86400}
)

// routeSet - все маршруты роутера в виде "METHOD /path" (обход chi.Walk).
func routeSet(t *testing.T, h http.Handler) map[string]bool {
	t.Helper()
	routes, ok := h.(chi.Routes)
	require.True(t, ok, "NewRouter возвращает chi.Routes")
	set := map[string]bool{}
	require.NoError(t, chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		set[method+" "+route] = true
		return nil
	}))
	return set
}
