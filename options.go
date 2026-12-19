package httpserver

import "log/slog"

// Option настраивает Server в New и NewDebug.
type Option func(*options)

type options struct {
	logger *slog.Logger
}

func defaultOptions() options {
	return options{logger: slog.Default()}
}

// WithLogger задаёт логгер сервера: в него пишет ErrorLog net/http (уровень
// Warn). nil — slog.Default(). Применяется и к debug-серверу.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		if l == nil {
			l = slog.Default()
		}
		o.logger = l
	}
}
