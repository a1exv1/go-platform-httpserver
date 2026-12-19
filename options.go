package httpserver

import (
	"log/slog"
	"net/http"
)

// Option настраивает Server в New и NewDebug.
type Option func(*options)

type options struct {
	logger     *slog.Logger
	middleware []func(http.Handler) http.Handler
}

func defaultOptions() options {
	return options{logger: slog.Default()}
}

// WithLogger задаёт логгер сервера: в него пишут access-log, стеки паник
// обработчиков (Error) и ErrorLog net/http (уровень Warn). nil — slog.Default().
// Применяется и к debug-серверу.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		if l == nil {
			l = slog.Default()
		}
		o.logger = l
	}
}

// WithMiddleware добавляет middleware (проверка подлинности и др.): они идут в
// порядке передачи после платформенных звеньев и перед mux. Повторные вызовы
// дописывают. nil-элемент — паника.
func WithMiddleware(mw ...func(http.Handler) http.Handler) Option {
	for _, m := range mw {
		if m == nil {
			panic("httpserver: WithMiddleware: nil middleware")
		}
	}
	return func(o *options) {
		o.middleware = append(o.middleware, mw...)
	}
}
