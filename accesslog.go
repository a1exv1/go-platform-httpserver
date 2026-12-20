package httpserver

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// accessLogMessage — сообщение записи access-log.
const accessLogMessage = "http request"

// accessLog — звено access-log: одна запись на запрос после ответа, в том
// числе когда обработчик паникует (запись делает defer). Поля: method, path
// (без query), route, status, duration, request_size (байт тела, прочитанных
// обработчиком), response_size, remote_addr, user_agent; code и err —
// только если заданы в Outcome; client_request_id — только если задан.
// request_id и trace_id добавляет из ctx логгер logx (см. WithLogger). Тела
// и заголовки не пишутся. path и user_agent приходят от клиента: длиннее
// maxFieldBytes (512 байт) они обрезаются по границе руны с пометкой "…"
// (см. truncateField).
//
// status — отправленный HTTP-статус; 200, если обработчик ничего не записал и
// вернулся; 0 (уровень Warn), если ответ оборвался паникой до заголовков.
func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := wrapResponse(w)
		var body *countingBody
		if r.Body != nil && r.Body != http.NoBody {
			body = &countingBody{ReadCloser: r.Body}
			r = r.WithContext(r.Context()) // копия: исходный запрос не меняется
			r.Body = body
		}
		completed := false
		defer func() {
			status := rw.Status()
			if status == 0 && completed {
				status = http.StatusOK // net/http отправит 200 после возврата
			}
			var reqSize int64
			if body != nil {
				reqSize = body.n
			}
			s.logAccess(r, status, time.Since(start), reqSize, rw.Written())
		}()
		next.ServeHTTP(rw, r)
		completed = true
	})
}

func (s *Server) logAccess(r *http.Request, status int, d time.Duration, reqSize, respSize int64) {
	ctx := r.Context()
	var (
		o                      Outcome
		route, clientRequestID string
	)
	if st := stateFrom(ctx); st != nil {
		o, route, clientRequestID = st.snapshot()
	}
	attrs := make([]slog.Attr, 0, 13)
	attrs = append(attrs,
		slog.String("method", r.Method),
		slog.String("path", truncateField(r.URL.Path)),
		slog.String("route", route),
		slog.Int("status", status),
	)
	if o.Code != "" {
		attrs = append(attrs, slog.String("code", o.Code))
	}
	attrs = append(attrs,
		slog.Duration("duration", d),
		slog.Int64("request_size", reqSize),
		slog.Int64("response_size", respSize),
		slog.String("remote_addr", r.RemoteAddr),
		slog.String("user_agent", truncateField(r.UserAgent())),
	)
	if o.Err != nil {
		attrs = append(attrs, slog.String("err", o.Err.Error()))
	}
	if clientRequestID != "" {
		attrs = append(attrs, slog.String("client_request_id", clientRequestID))
	}
	s.opts.logger.LogAttrs(ctx, accessLevel(o, status), accessLogMessage, attrs...)
}

// accessLevel — Outcome.Level, если задан; иначе по Outcome.Status, если
// задан; иначе по статусу ответа: ≥ 500 — Error, ≥ 400 — Warn, иначе Info.
// Статус 0 (ответ оборван до заголовков) — Warn.
func accessLevel(o Outcome, status int) slog.Level {
	if o.Level != nil {
		return o.Level.Level()
	}
	if o.Status != 0 {
		status = o.Status
	}
	switch {
	case status == 0:
		return slog.LevelWarn
	case status >= http.StatusInternalServerError:
		return slog.LevelError
	case status >= http.StatusBadRequest:
		return slog.LevelWarn
	default:
		return slog.LevelInfo
	}
}

// countingBody считает байты тела запроса, прочитанные обработчиком.
type countingBody struct {
	io.ReadCloser
	n int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	return n, err //nolint:wrapcheck // io.EOF и ошибки тела отдаются как есть
}

const (
	// maxFieldBytes — предел длины path и user_agent в записи access-log.
	maxFieldBytes = 512
	// truncMark — пометка обрезанного значения.
	truncMark = "…"
)

// truncateField обрезает значение длиннее maxFieldBytes байт: оставляет
// начало не длиннее maxFieldBytes−len(truncMark), не разрезая руну UTF-8, и
// дописывает truncMark. Байты, которые не складываются в руну UTF-8 (путь
// "%ff" после декодирования), заменяются на U+FFFD, и предел считается уже
// по замене: обработчик логов всё равно заменил бы их, и запись вышла бы за
// предел. Результат — корректный UTF-8 не длиннее maxFieldBytes. Значение не
// длиннее предела не меняется.
func truncateField(s string) string {
	if len(s) <= maxFieldBytes {
		return s
	}
	budget := maxFieldBytes - len(truncMark)
	var b strings.Builder
	b.Grow(maxFieldBytes)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		piece := s[i : i+size]
		if r == utf8.RuneError && size == 1 {
			piece = string(utf8.RuneError)
		}
		if b.Len()+len(piece) > budget {
			break
		}
		b.WriteString(piece)
		i += size
	}
	b.WriteString(truncMark)
	return b.String()
}
