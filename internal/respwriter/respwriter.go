// Package respwriter — обёртка http.ResponseWriter, которая запоминает статус,
// размер ответа и факт отправки заголовков. Её создаёт звено telemetry,
// access-log и recover берут её же: recover по ней понимает, ушли ли
// заголовки клиенту.
package respwriter

import (
	"bufio"
	"io"
	"net"
	"net/http"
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
// статус; 1xx, кроме 101 Switching Protocols, окончательным не считается.
func (w *Writer) WriteHeader(code int) {
	if !w.wroteHeader && (code < 100 || code > 199 || code == http.StatusSwitchingProtocols) {
		w.status = code
		w.wroteHeader = true
	}
	w.w.WriteHeader(code)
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
