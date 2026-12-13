package api

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger"
)

func TestRecoverer(t *testing.T) {
	tests := []struct {
		name       string
		handler    http.HandlerFunc
		wantStatus int
		wantBody   string
		wantLog    string
	}{
		{
			name:       "паника со строкой",
			handler:    func(http.ResponseWriter, *http.Request) { panic("boom") },
			wantStatus: http.StatusInternalServerError,
			wantBody:   `{"error":"internal server error"}`,
			wantLog:    "panic: boom",
		},
		{
			name:       "паника с ошибкой",
			handler:    func(http.ResponseWriter, *http.Request) { panic(assert.AnError) },
			wantStatus: http.StatusInternalServerError,
			wantBody:   `{"error":"internal server error"}`,
			wantLog:    "panic: " + assert.AnError.Error(),
		},
		{
			name: "без паники",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			},
			wantStatus: http.StatusNoContent,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&buf)
			t.Cleanup(func() { log.SetOutput(prev) })

			rr := httptest.NewRecorder()
			Recoverer(tt.handler).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/x", nil))

			assert.Equal(t, tt.wantStatus, rr.Code)
			if tt.wantBody != "" {
				assert.JSONEq(t, tt.wantBody, rr.Body.String())
				assert.Contains(t, buf.String(), tt.wantLog)
				assert.Contains(t, buf.String(), "goroutine", "в логе должен быть стек")
			} else {
				assert.Empty(t, buf.String())
			}
		})
	}
}

func TestRecovererRethrowsAbortHandler(t *testing.T) {
	h := Recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	require.PanicsWithValue(t, http.ErrAbortHandler, func() {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
	})
}

// Logging снаружи Recoverer видит итоговый статус 500.
func TestRecovererUnderLoggingLogsStatus500(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	h := Logging(Recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/x", nil))

	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.Contains(t, buf.String(), "GET /x 500")
}

// panicService паникует в ListBudgets; остальные методы не нужны (nil-интерфейс).
type panicService struct{ ledger.Service }

func (panicService) ListBudgets(context.Context, int64) ([]ledger.Budget, error) { panic("boom") }

// Recoverer подключён в NewRouter внутри Logging: паника сервиса даёт 500 с JSON-ошибкой, а в логе виден статус 500.
func TestNewRouterRecoversHandlerPanic(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	rr := httptest.NewRecorder()
	testRouter(panicService{}).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/budgets", nil))

	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.JSONEq(t, `{"error":"internal server error"}`, rr.Body.String())
	assert.Contains(t, buf.String(), "panic: boom")
	assert.Contains(t, buf.String(), "GET /api/budgets 500")
}

// Если ответ уже начат, Recoverer не дописывает 500 и JSON в тело, а только логирует панику.
func TestRecovererAfterResponseStarted(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	h := Recoverer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("part"))
		panic("boom")
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/x", nil))

	assert.Equal(t, http.StatusAccepted, rr.Code)
	assert.Equal(t, "part", rr.Body.String())
	assert.Contains(t, buf.String(), "panic: boom")
}
