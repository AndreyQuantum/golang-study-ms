package api

import (
	"context"
	"log"
	"net/http"
	"runtime/debug"
	"time"
)

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// logFields - данные для строки лога, которые узнают внутренние middleware (сейчас - id пользователя от RequireJWT).
// Logging стоит снаружи и не видит контекст, который создают внутренние слои, поэтому кладёт в контекст
// указатель на logFields, а RequireJWT его заполняет. Запрос обслуживается одной горутиной, мьютекс не нужен.
type logFields struct {
	userID int64
}

type logFieldsKey struct{}

// setLogUser сообщает Logging id пользователя текущего запроса (если запрос идёт через Logging).
func setLogUser(ctx context.Context, userID int64) {
	if lf, ok := ctx.Value(logFieldsKey{}).(*logFields); ok {
		lf.userID = userID
	}
}

// Logging пишет строку "METHOD path status duration" и, если запрос прошёл проверку JWT, " user=<id>".
func Logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		lf := &logFields{}
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), logFieldsKey{}, lf)))
		if lf.userID != 0 {
			log.Printf("%s %s %d %s user=%d", r.Method, r.URL.Path, rec.status, time.Since(start), lf.userID)
			return
		}
		log.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.status, time.Since(start))
	})
}

func JSONContentType(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		next.ServeHTTP(w, r)
	})
}

// Timeout ограничивает время обработки запроса: кладёт в контекст запроса дедлайн d и освобождает таймер
// после ответа. Ответ сам не пишет: 504 формирует handler, когда сервис вернёт ошибку по ctx.
// Handler, который не смотрит в ctx, middleware не прервёт.
func Timeout(d time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// startedWriter запоминает, что ответ уже начат (был WriteHeader или Write).
type startedWriter struct {
	http.ResponseWriter
	started bool
}

func (s *startedWriter) WriteHeader(code int) {
	s.started = true
	s.ResponseWriter.WriteHeader(code)
}

func (s *startedWriter) Write(b []byte) (int, error) {
	s.started = true
	return s.ResponseWriter.Write(b)
}

// Recoverer ловит панику обработчика: пишет её значение и стек в лог и отвечает 500 {"error":"internal server error"}.
// http.ErrAbortHandler - штатный способ оборвать ответ, его пробрасывает дальше net/http. Timeout запускает обработчик
// в той же горутине, поэтому Recoverer внутри Logging ловит панику и любого обработчика, и middleware под ним;
// Logging снаружи видит итоговый статус 500. Если ответ уже начат, 500 не пишется (клиент получил свой статус и
// часть тела), паника только попадает в лог; Logging в этом случае покажет 500, хотя клиент получил другой статус.
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &startedWriter{ResponseWriter: w}
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if rec == http.ErrAbortHandler {
				panic(rec)
			}
			log.Printf("panic: %v %s %s\n%s", rec, r.Method, r.URL.Path, debug.Stack())
			if !sw.started {
				writeError(w, http.StatusInternalServerError, "internal server error")
			}
		}()
		next.ServeHTTP(sw, r)
	})
}
