package httpserver

import (
	"fmt"
	"log/slog"
	"net/http"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Option настраивает Server в New и NewDebug.
type Option func(*options)

type options struct {
	logger     *slog.Logger
	middleware []func(http.Handler) http.Handler

	// Заголовки CORS от адаптеров протоколов (WithCORSHeaders).
	corsAllowed []string
	corsExposed []string

	// nil — глобальный провайдер или пропагатор OTel; его берут при сборке
	// цепочки (первый Handler или Start), а не в New.
	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider
	propagator     propagation.TextMapPropagator
}

func defaultOptions() options {
	return options{logger: slog.Default()}
}

// WithLogger задаёт логгер сервера: в него пишут access-log, стеки паник
// обработчиков (Error) и ErrorLog net/http (уровень Warn). nil — slog.Default().
// Применяется и к debug-серверу.
//
// request_id и trace_id попадают в записи, только если логгер создан
// logx.New (go-platform-core): его хендлер берёт request_id из ctx
// (logx.With), а trace_id и span_id — из спана в ctx. Логгер на обычном
// хендлере slog их не пишет. Дополнительный хендлер (например, мост OTel Logs)
// подключают к логгеру logx опцией logx.WithHandler: он получает request_id,
// но не trace_id (мост OTel Logs берёт его из ctx сам).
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
// дописывают. nil-элемент — паника: он уронил бы каждый запрос, поэтому
// ошибка видна при сборке. У debug-сервера не действует.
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

// WithCORSHeaders добавляет заголовки протокола RPC к CORS: allowed — в
// Access-Control-Allow-Headers, exposed — в Access-Control-Expose-Headers.
// Ядро не знает заголовков конкретных протоколов: их отдаёт адаптер, сервис
// передаёт опцией. Повторные вызовы дописывают. Действует только при
// непустом Config.CORS.AllowedOrigins. Элемент, не являющийся токеном
// HTTP, — паника. У debug-сервера не действует.
func WithCORSHeaders(allowed, exposed []string) Option {
	for _, v := range allowed {
		if !validToken(v) {
			panic(fmt.Sprintf("httpserver: WithCORSHeaders: %q is not a valid HTTP token", v))
		}
	}
	for _, v := range exposed {
		if !validToken(v) {
			panic(fmt.Sprintf("httpserver: WithCORSHeaders: %q is not a valid HTTP token", v))
		}
	}
	return func(o *options) {
		o.corsAllowed = append(o.corsAllowed, allowed...)
		o.corsExposed = append(o.corsExposed, exposed...)
	}
}

// WithTracerProvider задаёт провайдер трассировки звена telemetry. nil —
// otel.GetTracerProvider() на момент сборки цепочки (первый Handler или
// Start). Глобальный провайдер OTel, пока его не задали, — делегат: он
// переходит на провайдер первого otel.SetTracerProvider, даже если тот вызван
// после сборки цепочки. Поэтому порядок otelx.Setup и New не важен; повторная
// замена глобального провайдера после сборки не подхватывается. У
// debug-сервера не действует.
func WithTracerProvider(tp trace.TracerProvider) Option {
	return func(o *options) { o.tracerProvider = tp }
}

// WithMeterProvider задаёт провайдер метрик звена telemetry. nil —
// otel.GetMeterProvider() на момент сборки цепочки (первый Handler или
// Start). Как у WithTracerProvider, глобальный провайдер-делегат переходит на
// провайдер первого otel.SetMeterProvider, даже заданный после сборки. У
// debug-сервера не действует.
func WithMeterProvider(mp metric.MeterProvider) Option {
	return func(o *options) { o.meterProvider = mp }
}

// WithPropagator задаёт пропагатор, которым звено telemetry извлекает
// контекст из заголовков запроса (Extract). nil — otel.GetTextMapPropagator()
// на момент сборки цепочки (первый Handler или Start). Extract глобального
// пропагатора-делегата переходит на пропагатор первого
// otel.SetTextMapPropagator и после сборки. Но его Fields() — заголовки в
// Access-Control-Allow-Headers — читаются один раз при сборке: при CORS
// глобальный пропагатор задают до первого Handler или Start. У debug-сервера
// не действует.
func WithPropagator(p propagation.TextMapPropagator) Option {
	return func(o *options) { o.propagator = p }
}

// resolvedTracerProvider — провайдер из опции или глобальный.
func (o *options) resolvedTracerProvider() trace.TracerProvider {
	if o.tracerProvider != nil {
		return o.tracerProvider
	}
	return otel.GetTracerProvider()
}

// resolvedMeterProvider — провайдер из опции или глобальный.
func (o *options) resolvedMeterProvider() metric.MeterProvider {
	if o.meterProvider != nil {
		return o.meterProvider
	}
	return otel.GetMeterProvider()
}

// resolvedPropagator — пропагатор из опции или глобальный.
func (o *options) resolvedPropagator() propagation.TextMapPropagator {
	if o.propagator != nil {
		return o.propagator
	}
	return otel.GetTextMapPropagator()
}
