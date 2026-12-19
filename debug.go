package httpserver

import (
	"net/http"
	"net/http/pprof"

	"github.com/a1exv1/go-platform-core/health"
)

// NewDebug создаёт debug-сервер: пробы Kubernetes, метрики и pprof. Сетевого
// I/O нет: порт открывает Start. Адрес по умолчанию — ":8081".
//
// Маршруты:
//   - GET /livez, GET /readyz, GET /startupz — обработчики h;
//   - GET /metrics — metrics, если он не nil; иначе путь не зарегистрирован
//     и отвечает 404;
//   - /debug/pprof/ (профили по имени через pprof.Index), /debug/pprof/cmdline,
//     /debug/pprof/symbol, а также /debug/pprof/profile и /debug/pprof/trace:
//     они идут seconds секунд. Сами pprof.Profile и pprof.Trace продлевают
//     дедлайн записи на это время; LongLived на них — страховка, чтобы
//     WriteTimeout не оборвал ответ, если это поведение net/http/pprof
//     изменится.
//
// Цепочка middleware — только recover: без состояния запроса, трассировки,
// request-id, access-log и CORS, пробы не засоряют телеметрию. Из опций
// действует только WithLogger; WithTracerProvider, WithMeterProvider,
// WithPropagator, WithMiddleware и WithCORSHeaders игнорируются, как и поля
// Config.CORS и Config.IgnoreRemoteContext. Drain у debug-сервера ничего не
// делает: пробы должны отвечать до конца остановки.
//
// Debug-сервер не должен быть доступен снаружи: пробы выводят тексты ошибок
// проверок, а pprof раскрывает внутренности процесса.
//
// h == nil — ошибка программиста, паника. Ошибка возвращается только от
// Config.Validate.
//
// Импорт net/http/pprof в init регистрирует обработчики на
// http.DefaultServeMux; библиотека его не обслуживает, маршруты debug-сервера
// живут на собственном mux.
func NewDebug(cfg Config, h *health.Health, metrics http.Handler, opts ...Option) (*Server, error) {
	if h == nil {
		panic("httpserver: NewDebug: nil health")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	o := defaultOptions()
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	s := newServer(cfg.withDefaults(defaultDebugAddr), o)
	s.debug = true

	s.mux.Handle("GET /livez", h.LiveHandler())
	s.mux.Handle("GET /readyz", h.ReadyHandler())
	s.mux.Handle("GET /startupz", h.StartupHandler())
	if metrics != nil {
		s.mux.Handle("GET /metrics", metrics)
	}
	s.mux.HandleFunc("/debug/pprof/", pprof.Index)
	s.mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	s.mux.Handle("/debug/pprof/profile", LongLived(http.HandlerFunc(pprof.Profile)))
	s.mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	s.mux.Handle("/debug/pprof/trace", LongLived(http.HandlerFunc(pprof.Trace)))
	return s, nil
}
