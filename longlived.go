package httpserver

import (
	"context"
	"net/http"
	"time"
)

// stoppingKey — ключ контекста запроса для канала Stopping.
type stoppingKey struct{}

// LongLived снимает с обработчика дедлайны чтения и записи сервера
// (ReadTimeout, WriteTimeout): отдача больших файлов, стримы RPC. В HTTP/2
// эти таймауты действуют на поток, поэтому дедлайны снимаются через
// http.ResponseController с нулевым временем. Если ResponseWriter не умеет
// менять дедлайны (http.ErrNotSupported) или сброс не удался, запрос всё равно
// идёт в h: LongLived не отказывает в обслуживании.
//
// Обработчик сам следит за ctx запроса и за Stopping: без дедлайнов его не
// оборвёт сервер, остановку он должен заметить сам. Публичный контракт для
// адаптеров RPC.
func LongLived(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		// Ошибки намеренно игнорируются: ErrNotSupported — штатный случай
		// (httptest.ResponseRecorder), остальные не повод ронять запрос.
		_ = rc.SetReadDeadline(time.Time{})
		_ = rc.SetWriteDeadline(time.Time{})
		h.ServeHTTP(w, r)
	})
}

// Stopping закрывается, когда сервер, обслуживающий запрос, начал Stop.
// Долгие обработчики и стримы завершаются по нему, не дожидаясь отмены ctx.
// Без middleware ядра возвращает nil: чтение из такого канала блокируется
// навсегда. Публичный контракт для адаптеров RPC.
func Stopping(ctx context.Context) <-chan struct{} {
	ch, _ := ctx.Value(stoppingKey{}).(<-chan struct{})
	return ch
}
