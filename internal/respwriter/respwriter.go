// Package respwriter — обёртка http.ResponseWriter, которая запоминает статус,
// размер ответа и факт отправки заголовков. Её создаёт звено access-log, а
// recover по ней понимает, ушли ли заголовки клиенту.
package respwriter

import (
	"bufio"
	"net"
	"net/http"
)

// Writer — обёртка ResponseWriter. Не безопасна для одновременного вызова,
// как и сам http.ResponseWriter.
//
// Unwrap открывает исходный ResponseWriter для http.ResponseController
// (дедлайны, Flush, Hijack, EnableFullDuplex). Flush и Hijack реализованы
// и напрямую: обработчики, которые проверяют http.Flusher и http.Hijacker
// приведением типа, работают так же, как без обёртки.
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

// Flush отправляет буфер клиенту через http.ResponseController. Ошибку
// интерфейс http.Flusher вернуть не может: её увидит следующий Write.
func (w *Writer) Flush() {
	w.markHeader()
	_ = http.NewResponseController(w.w).Flush()
}

// Hijack забирает соединение через http.ResponseController; в HTTP/2 и у
// ResponseWriter без поддержки — ошибка с http.ErrNotSupported.
func (w *Writer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.w).Hijack() //nolint:wrapcheck // ошибка ResponseController отдаётся как есть
}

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
