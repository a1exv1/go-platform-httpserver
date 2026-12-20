package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/a1exv1/go-platform-httpserver/internal/respwriter"
)

const (
	// panicMessage — сообщение записи со стеком паники.
	panicMessage = "http handler panic"
	// superfluousMessage — сообщение записи о лишнем WriteHeader.
	superfluousMessage = "http: superfluous response.WriteHeader call"
)

// recoverer — звено recover. Паника до отправки заголовков: ответ 500 без
// тела и без заголовков обработчика (остаются только платформенные, см.
// dropHandlerHeaders), стек — отдельной записью Error,
// Outcome{Status: 500, Err}. Паника после заголовков: стек в лог,
// Outcome{Status: 500, Err, Level: Error} (статус клиенту уже ушёл, но спан —
// ошибка), затем
// panic(http.ErrAbortHandler) — net/http рвёт соединение (HTTP/1) или поток
// (HTTP/2), и клиент не примет обрезанный ответ за успешный.
// http.ErrAbortHandler от обработчика пробрасывается без стека; в Outcome.Err
// он попадает, только если причина ещё не задана.
//
// После успешного Hijack заголовки считаются отправленными: recover не пишет
// в захваченное соединение, а только пробрасывает http.ErrAbortHandler.
//
// Обёртку ResponseWriter создаёт telemetry; без неё (debug-сервер) recover
// оборачивает сам. Здесь же обёртке задаётся запись о лишнем WriteHeader:
// recover есть в обеих цепочках. В публичной он стоит после request-id и
// telemetry, поэтому запись несёт request_id и trace_id; в debug-сервере этих
// звеньев нет, и запись идёт без них.
func (s *Server) recoverer(next http.Handler) http.Handler {
	report := s.reportSuperfluous // одно значение метода на звено, не на запрос
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := wrapResponse(w)
		rw.OnSuperfluous(r.Context(), report)
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			s.handlePanic(rw, r, v)
		}()
		next.ServeHTTP(rw, r)
	})
}

// reportSuperfluous пишет запись Warn о лишнем WriteHeader (см. recoverer).
func (s *Server) reportSuperfluous(ctx context.Context, code, sent int, caller string) {
	s.opts.logger.LogAttrs(ctx, slog.LevelWarn, superfluousMessage,
		slog.Int("status", code),
		slog.Int("sent_status", sent),
		slog.String("caller", caller),
	)
}

func (s *Server) handlePanic(rw *respwriter.Writer, r *http.Request, v any) {
	ctx := r.Context()
	st := stateFrom(ctx)
	if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
		if st != nil {
			st.updateOutcome(func(o *Outcome) {
				if o.Err == nil {
					o.Err = err
				}
			})
		}
		panic(v)
	}

	s.opts.logger.LogAttrs(ctx, slog.LevelError, panicMessage,
		slog.String("panic", fmt.Sprint(v)),
		slog.String("stack", string(debug.Stack())),
	)
	cause := fmt.Errorf("panic: %v", v)

	if rw.WroteHeader() {
		if st != nil {
			st.updateOutcome(func(o *Outcome) {
				*o = Outcome{Status: http.StatusInternalServerError, Err: cause, Level: slog.LevelError}
			})
		}
		panic(http.ErrAbortHandler)
	}

	if st != nil {
		st.updateOutcome(func(o *Outcome) { *o = Outcome{Status: http.StatusInternalServerError, Err: cause} })
	}
	dropHandlerHeaders(rw.Header())
	rw.WriteHeader(http.StatusInternalServerError)
}

// dropHandlerHeaders удаляет перед пустым ответом 500 все заголовки, кроме
// платформенных: X-Request-Id, X-Trace-Id, Access-Control-*, Vary,
// Connection. Заголовки, выставленные обработчиком до паники (Set-Cookie,
// Location, Cache-Control, ETag, Content-Type, Content-Length и др.), к ответу
// об ошибке не относятся: cookie или кеширование ошибки клиенту вредны.
func dropHandlerHeaders(h http.Header) {
	for k := range h {
		switch {
		case k == requestIDHeader, k == traceIDHeader, k == "Vary", k == "Connection",
			strings.HasPrefix(k, "Access-Control-"):
		default:
			delete(h, k)
		}
	}
}
