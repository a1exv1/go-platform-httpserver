// Package respwriter — обёртка http.ResponseWriter, которая запоминает статус,
// размер ответа и факт отправки заголовков. Её создаёт звено telemetry,
// access-log и recover берут её же: recover по ней понимает, ушли ли
// заголовки клиенту.
package respwriter

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"runtime"
	"strings"
)

// Writer — обёртка ResponseWriter. Не безопасна для одновременного вызова,
// как и сам http.ResponseWriter.
//
// Unwrap открывает исходный ResponseWriter для http.ResponseController
// (дедлайны, EnableFullDuplex). Flush, FlushError, Hijack и ReadFrom
// реализованы напрямую: обработчики, которые проверяют http.Flusher,
// http.Hijacker и io.ReaderFrom приведением типа, работают так же, как без
// обёртки, а http.ResponseController получает ошибку Flush.
type Writer struct {
	w           http.ResponseWriter
	status      int
	written     int64
	wroteHeader bool
	// superfluous и superfluousCtx — обработчик лишнего WriteHeader и
	// контекст запроса для него (OnSuperfluous).
	superfluous    func(ctx context.Context, code, sent int, caller string)
	superfluousCtx context.Context //nolint:containedctx // ctx нужен обработчику при лишнем WriteHeader позже, внутри обработчика запроса
}

// Wrap оборачивает w.
func Wrap(w http.ResponseWriter) *Writer {
	return &Writer{w: w}
}

// Header возвращает заголовки исходного ResponseWriter.
func (w *Writer) Header() http.Header {
	return w.w.Header()
}

// WriteHeader передаёт статус дальше. Запоминается первый окончательный
// статус; 1xx, кроме 101 Switching Protocols, окончательным не считается и
// до окончательного передаётся сколько угодно раз.
//
// Вызов после окончательного статуса (или после Write, Flush, Hijack) лишний.
// Если задан OnSuperfluous, такой вызов дальше не передаётся, а уходит в
// обработчик OnSuperfluous с местом вызова: предупреждение net/http
// «superfluous response.WriteHeader call» указало бы на эту обёртку, а не на
// код, который ошибся. Без OnSuperfluous вызов передаётся как есть.
func (w *Writer) WriteHeader(code int) {
	if w.wroteHeader && w.superfluous != nil {
		w.superfluous(w.superfluousCtx, code, w.status, callerOutside())
		return
	}
	if !w.wroteHeader && (code < 100 || code > 199 || code == http.StatusSwitchingProtocols) {
		w.status = code
		w.wroteHeader = true
	}
	w.w.WriteHeader(code)
}

// OnSuperfluous задаёт обработчик лишнего WriteHeader и контекст запроса,
// который он получит: code — статус лишнего вызова, sent — уже отправленный,
// caller — «функция (файл:строка)» первого кадра вне net/http и этого пакета.
// Контекст хранится отдельно, чтобы f можно было создать один раз, а не
// замыканием на каждый запрос. Не безопасен для одновременного вызова с
// WriteHeader.
func (w *Writer) OnSuperfluous(ctx context.Context, f func(ctx context.Context, code, sent int, caller string)) {
	w.superfluousCtx = ctx
	w.superfluous = f
}

// selfPrefix — префикс имён функций этого пакета в кадрах стека.
const selfPrefix = "github.com/a1exv1/go-platform-httpserver/internal/respwriter."

// callerOutside — первый кадр стека вне net/http и этого пакета, в формате
// net/http: «функция (файл:строка)». Так net/http называет место лишнего
// WriteHeader, пропуская свои кадры (http.Error и др.).
func callerOutside() string {
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:]) // 0 — Callers, 1 — callerOutside
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if !strings.HasPrefix(f.Function, "net/http.") && !strings.HasPrefix(f.Function, selfPrefix) {
			return fmt.Sprintf("%s (%s:%d)", f.Function, path.Base(f.File), f.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

// Write пишет тело; первая запись без WriteHeader означает статус 200.
func (w *Writer) Write(b []byte) (int, error) {
	w.markHeader()
	n, err := w.w.Write(b)
	w.written += int64(n)
	return n, err //nolint:wrapcheck // ошибка ResponseWriter отдаётся как есть
}

// Flush отправляет буфер клиенту (http.Flusher). Ошибку интерфейс вернуть
// не может: её отдаёт FlushError.
func (w *Writer) Flush() {
	_ = w.FlushError()
}

// FlushError отправляет буфер клиенту через http.ResponseController и
// возвращает его ошибку; http.ResponseController.Flush вызывает именно её.
// Заголовки считаются отправленными только при успехе.
func (w *Writer) FlushError() error {
	err := http.NewResponseController(w.w).Flush()
	if err == nil {
		w.markHeader()
	}
	return err //nolint:wrapcheck // ошибка ResponseController отдаётся как есть
}

// Hijack забирает соединение через http.ResponseController; в HTTP/2 и у
// ResponseWriter без поддержки — ошибка с http.ErrNotSupported. После
// успеха ответ считается отправленным со статусом 101: recover не пишет
// заголовки в захваченное соединение.
func (w *Writer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(w.w).Hijack()
	if err == nil && !w.wroteHeader {
		w.status = http.StatusSwitchingProtocols
		w.wroteHeader = true
	}
	return conn, brw, err //nolint:wrapcheck // ошибка ResponseController отдаётся как есть
}

// ReadFrom копирует src в тело (io.ReaderFrom): у net/http это путь
// sendfile. Без io.ReaderFrom у исходного ResponseWriter — обычный io.Copy.
func (w *Writer) ReadFrom(src io.Reader) (int64, error) {
	w.markHeader()
	var (
		n   int64
		err error
	)
	if rf, ok := w.w.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(src)
	} else {
		n, err = io.Copy(writerOnly{w.w}, src)
	}
	w.written += n
	return n, err //nolint:wrapcheck // ошибка копирования отдаётся как есть
}

// writerOnly скрывает ReadFrom, чтобы io.Copy не зациклился.
type writerOnly struct{ io.Writer }

// Unwrap возвращает исходный ResponseWriter (для http.ResponseController).
func (w *Writer) Unwrap() http.ResponseWriter {
	return w.w
}

// Status — окончательный статус ответа; 0, пока заголовки не отправлены.
func (w *Writer) Status() int {
	return w.status
}

// Written — сколько байт тела записано.
func (w *Writer) Written() int64 {
	return w.written
}

// WroteHeader сообщает, ушли ли заголовки (WriteHeader, Write или Flush).
func (w *Writer) WroteHeader() bool {
	return w.wroteHeader
}

// markHeader отмечает неявный статус 200: так делает net/http при первой
// записи тела или Flush.
func (w *Writer) markHeader() {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
}
