package httpserver

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// longLivedDeadlineMessage — сообщение записи об ошибке снятия дедлайнов.
const longLivedDeadlineMessage = "http long-lived deadlines not reset"

// LongLived снимает с обработчика дедлайны чтения и записи сервера
// (ReadTimeout, WriteTimeout): отдача больших файлов, стримы RPC. В HTTP/2
// эти таймауты действуют на поток, поэтому дедлайны снимаются через
// http.ResponseController с нулевым временем. Если ResponseWriter не умеет
// менять дедлайны (http.ErrNotSupported) или сброс не удался, запрос всё равно
// идёт в h: LongLived не отказывает в обслуживании. Ошибки сброса пишутся
// одной записью Debug в логгер сервера (WithLogger), если запрос прошёл
// через цепочку сервера; без неё не пишутся.
//
// Обработчик сам следит за ctx запроса и за Stopping: без дедлайнов его не
// оборвёт сервер, остановку он должен заметить сам. Публичный контракт для
// адаптеров RPC.
func LongLived(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		// Ошибка не прерывает запрос: ErrNotSupported — штатный случай
		// (httptest.ResponseRecorder), остальные не повод ронять запрос.
		readErr := rc.SetReadDeadline(time.Time{})
		writeErr := rc.SetWriteDeadline(time.Time{})
		if readErr != nil || writeErr != nil {
			logDeadlineErrors(r.Context(), readErr, writeErr)
		}
		h.ServeHTTP(w, r)
	})
}

// logDeadlineErrors пишет ошибки снятия дедлайнов одной записью Debug в
// логгер сервера из состояния запроса; без middleware ядра — ничего.
func logDeadlineErrors(ctx context.Context, readErr, writeErr error) {
	st := stateFrom(ctx)
	if st == nil || st.logger == nil || !st.logger.Enabled(ctx, slog.LevelDebug) {
		return
	}
	attrs := make([]slog.Attr, 0, 2)
	if readErr != nil {
		attrs = append(attrs, slog.String("read_err", readErr.Error()))
	}
	if writeErr != nil {
		attrs = append(attrs, slog.String("write_err", writeErr.Error()))
	}
	st.logger.LogAttrs(ctx, slog.LevelDebug, longLivedDeadlineMessage, attrs...)
}

// Stopping закрывается, когда сервер, обслуживающий запрос, начал Stop.
// Долгие обработчики и стримы завершаются по нему, не дожидаясь отмены ctx.
// Без middleware ядра возвращает nil: чтение из такого канала блокируется
// навсегда. Публичный контракт для адаптеров RPC.
func Stopping(ctx context.Context) <-chan struct{} {
	if st := stateFrom(ctx); st != nil {
		return st.stopping
	}
	return nil
}
