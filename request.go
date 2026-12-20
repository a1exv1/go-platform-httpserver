package httpserver

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
)

// Outcome — итог запроса для access-log и телеметрии, когда HTTP-статус его не
// отражает (gRPC отвечает 200 и при ошибке). Публичный контракт для адаптеров RPC.
type Outcome struct {
	// Status — эквивалентный HTTP-статус: уровень access-log, статус спана,
	// error.type при пустом Code.
	Status int
	// Code — error.type в метрике и спане ("not_found"); пусто — по Status.
	Code string
	// Err — причина: только в access-log. Клиенту не уходит никогда, в спан и
	// метрики не попадает (текст может содержать секреты).
	Err error
	// Level — уровень access-log; nil — выводится из Status. Пример:
	// Unimplemented — 501, но Warn (ошибка клиента).
	Level slog.Leveler
}

// requestState — состояние одного запроса. Создаётся звеном state и лежит в
// контексте запроса под одним ключом.
type requestState struct {
	mu              sync.Mutex
	outcome         Outcome
	route           string
	stopping        <-chan struct{}
	requestID       string
	clientRequestID string // присланный X-Request-Id при IgnoreRemoteContext
	// logger — логгер сервера (WithLogger): LongLived пишет в него ошибки
	// снятия дедлайнов. Задаётся звеном state и не меняется.
	logger *slog.Logger
}

// snapshot возвращает итог, маршрут и присланный клиентом request-id.
func (st *requestState) snapshot() (o Outcome, route, clientRequestID string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.outcome, st.route, st.clientRequestID
}

// updateOutcome меняет итог под блокировкой.
func (st *requestState) updateOutcome(f func(*Outcome)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	f(&st.outcome)
}

type requestStateKey struct{}

// stateFrom возвращает состояние запроса или nil без middleware ядра.
func stateFrom(ctx context.Context) *requestState {
	st, _ := ctx.Value(requestStateKey{}).(*requestState)
	return st
}

// SetOutcome записывает итог текущего запроса. Безопасна при одновременном
// вызове; побеждает последний вызов. Без middleware ядра ничего не делает.
func SetOutcome(ctx context.Context, o Outcome) {
	st := stateFrom(ctx)
	if st == nil {
		return
	}
	st.mu.Lock()
	st.outcome = o
	st.mu.Unlock()
}

// RequestID — идентификатор текущего запроса (входящий X-Request-Id или
// созданный ядром). Пусто без middleware ядра. Пропагатор сервиса читает его
// в Inject, чтобы передать дальше.
func RequestID(ctx context.Context) string {
	st := stateFrom(ctx)
	if st == nil {
		return ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.requestID
}

// routeOf превращает шаблон ServeMux ("GET api.local/files/{id}") в маршрут
// без метода и хоста ("/files/{id}"). Пустой шаблон даёт пустой маршрут.
func routeOf(pattern string) string {
	if _, rest, ok := strings.Cut(pattern, " "); ok {
		pattern = rest
	}
	if i := strings.IndexByte(pattern, '/'); i > 0 {
		pattern = pattern[i:]
	}
	return pattern
}

// state — внешнее звено цепочки. Создаёт состояние запроса: маршрут из
// шаблона mux, канал остановки. После Drain ставит в ответ Connection: close:
// HTTP/1 закрывает соединение после ответа, HTTP/2 шлёт GOAWAY.
func (s *Server) state(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.draining.Load() {
			w.Header().Set("Connection", "close")
		}
		// Для CONNECT ServeMux.Handler возвращает путь запроса, а не шаблон:
		// маршрут пустой, иначе http.route получит неограниченную кардинальность.
		var pattern string
		if r.Method != http.MethodConnect {
			_, pattern = s.mux.Handler(r)
		}
		st := &requestState{
			route:    routeOf(pattern),
			stopping: s.stopping,
			logger:   s.opts.logger,
		}
		ctx := context.WithValue(r.Context(), requestStateKey{}, st)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
