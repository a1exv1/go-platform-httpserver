package httpserver

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/semconv/v1.45.0/httpconv"
	"go.opentelemetry.io/otel/trace"

	"github.com/a1exv1/go-platform-httpserver/internal/respwriter"
)

const (
	// instrumentationName — имя области инструментирования трассировки и метрик.
	instrumentationName = "github.com/a1exv1/go-platform-httpserver"
	// traceIDHeader — заголовок ответа с trace_id спана запроса.
	traceIDHeader = "X-Trace-Id"
	// telemetryInstrumentMessage — сообщение записи об отказе создать инструмент.
	telemetryInstrumentMessage = "http telemetry instrument"
)

// durationBuckets — границы гистограммы http.server.request.duration:
// рекомендация semconv 0.005…10 s и долгие запросы 30, 60, 120 s.
var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10, 30, 60, 120}

// knownMethods — методы, которые semconv HTTP перечисляет явно; остальные в
// атрибутах и имени спана заменяются на _OTHER/HTTP (кардинальность).
var knownMethods = map[string]httpconv.RequestMethodAttr{
	http.MethodConnect: httpconv.RequestMethodConnect,
	http.MethodDelete:  httpconv.RequestMethodDelete,
	http.MethodGet:     httpconv.RequestMethodGet,
	http.MethodHead:    httpconv.RequestMethodHead,
	http.MethodOptions: httpconv.RequestMethodOptions,
	http.MethodPatch:   httpconv.RequestMethodPatch,
	http.MethodPost:    httpconv.RequestMethodPost,
	http.MethodPut:     httpconv.RequestMethodPut,
	http.MethodTrace:   httpconv.RequestMethodTrace,
	"QUERY":            httpconv.RequestMethodQuery,
}

// telemetry — звено телеметрии; инструменты создаются один раз на Server.
type telemetry struct {
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	duration   httpconv.ServerRequestDuration
	active     httpconv.ServerActiveRequests
	ignore     bool // Config.IgnoreRemoteContext
}

// newTelemetry берёт провайдеры и пропагатор из опций (nil — глобальные на
// момент вызова) и создаёт инструменты. Отказ создать инструмент не мешает
// работе: запись Warn, инструмент — noop.
func (s *Server) newTelemetry() *telemetry {
	meter := s.opts.resolvedMeterProvider().Meter(instrumentationName, metric.WithSchemaURL(semconv.SchemaURL))
	duration, err := httpconv.NewServerRequestDuration(meter, metric.WithExplicitBucketBoundaries(durationBuckets...))
	if err != nil {
		s.warnInstrument(duration.Name(), err)
	}
	active, err := httpconv.NewServerActiveRequests(meter)
	if err != nil {
		s.warnInstrument(active.Name(), err)
	}
	return &telemetry{
		tracer:     s.opts.resolvedTracerProvider().Tracer(instrumentationName, trace.WithSchemaURL(semconv.SchemaURL)),
		propagator: s.opts.resolvedPropagator(),
		duration:   duration,
		active:     active,
		ignore:     s.cfg.IgnoreRemoteContext,
	}
}

func (s *Server) warnInstrument(name string, err error) {
	s.opts.logger.LogAttrs(context.Background(), slog.LevelWarn, telemetryInstrumentMessage,
		slog.String("instrument", name),
		slog.String("err", err.Error()),
	)
}

// telemetry — звено telemetry: Extract пропагатора, спан SERVER, метрики
// http.server.request.duration и http.server.active_requests, заголовок ответа
// X-Trace-Id (до вызова следующего звена, если контекст спана валиден).
//
// Имя спана — "{METHOD} {route}", без маршрута — "{METHOD}"; неизвестный
// semconv метод — "HTTP" и http.request.method=_OTHER. error.type —
// Outcome.Code; иначе статус (Outcome.Status, если задан, иначе HTTP-статус)
// ≥ 500; иначе _OTHER, если ответ оборван до заголовков. Статус спана Error —
// при том же статусе ≥ 500 или обрыве; Outcome.Err в спан не попадает.
//
// При IgnoreRemoteContext контекст запроса из заголовков не извлекается:
// Extract идёт в отдельный контекст только ради ссылки (link) на присланный
// спан, сам спан — новый корневой, sampled клиента не действует.
//
// Здесь создаётся единственная обёртка ResponseWriter: access-log и recover
// берут её же.
func (s *Server) telemetry(next http.Handler) http.Handler {
	t := s.newTelemetry()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := wrapResponse(w)
		ctx := r.Context()
		st := stateFrom(ctx)
		var route string
		if st != nil {
			route = st.route // задан звеном state до цепочки и не меняется
		}
		method, known := knownMethods[r.Method]
		if !known {
			method = httpconv.RequestMethodOther
		}
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		proto := protocolVersion(r)

		opts := []trace.SpanStartOption{
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(requestAttrs(r, method, known, scheme, proto, route)...),
		}
		carrier := propagation.HeaderCarrier(r.Header)
		if t.ignore {
			opts = append(opts, trace.WithNewRoot())
			//nolint:contextcheck // пустой ctx намеренно: из него берётся только присланный контекст трассы, значения запроса не нужны
			remote := trace.SpanContextFromContext(t.propagator.Extract(context.Background(), carrier))
			if remote.IsValid() {
				opts = append(opts, trace.WithLinks(trace.Link{SpanContext: remote}))
			}
		} else {
			ctx = t.propagator.Extract(ctx, carrier)
		}
		ctx, span := t.tracer.Start(ctx, spanName(r.Method, known, route), opts...)
		if sc := span.SpanContext(); sc.IsValid() {
			rw.Header().Set(traceIDHeader, sc.TraceID().String())
		}

		t.active.Add(ctx, 1, method, scheme)
		completed := false
		defer func() {
			t.active.Add(ctx, -1, method, scheme)
			t.finish(ctx, span, st, rw, completed, time.Since(start), method, scheme, proto, route)
		}()
		next.ServeHTTP(rw, r.WithContext(ctx))
		completed = true
	})
}

// finish дописывает в спан итог запроса, завершает его и пишет длительность.
// Вызывается и при панике, которая идёт наружу (ответ оборван).
func (t *telemetry) finish(ctx context.Context, span trace.Span, st *requestState, rw *respwriter.Writer,
	completed bool, d time.Duration, method httpconv.RequestMethodAttr, scheme, proto, route string,
) {
	status := rw.Status()
	if status == 0 && completed {
		status = http.StatusOK // net/http отправит 200 после возврата
	}
	var o Outcome
	if st != nil {
		o, _, _ = st.snapshot()
	}
	effective := status
	if o.Status != 0 {
		effective = o.Status
	}
	aborted := status == 0

	var errType string
	switch {
	case o.Code != "":
		errType = o.Code
	case effective >= http.StatusInternalServerError:
		errType = strconv.Itoa(effective)
	case aborted:
		errType = string(httpconv.ErrorTypeOther)
	}

	attrs := make([]attribute.KeyValue, 0, 4)
	attrs = append(attrs, semconv.NetworkProtocolVersion(proto))
	if route != "" {
		attrs = append(attrs, semconv.HTTPRoute(route))
	}
	if status != 0 {
		attrs = append(attrs, semconv.HTTPResponseStatusCode(status))
	}
	if errType != "" {
		attrs = append(attrs, semconv.ErrorTypeKey.String(errType))
	}

	if status != 0 {
		span.SetAttributes(semconv.HTTPResponseStatusCode(status))
	}
	if errType != "" {
		span.SetAttributes(semconv.ErrorTypeKey.String(errType))
	}
	if effective >= http.StatusInternalServerError || aborted {
		span.SetStatus(codes.Error, "")
	}
	span.End()

	t.duration.Record(ctx, d.Seconds(), method, scheme, attrs...)
}

// spanName — "{METHOD} {route}", без маршрута — "{METHOD}"; неизвестный
// метод — "HTTP" (semconv).
func spanName(method string, known bool, route string) string {
	if !known {
		method = "HTTP"
	}
	if route == "" {
		return method
	}
	return method + " " + route
}

// requestAttrs — атрибуты спана, известные до обработчика (semconv HTTP
// server v1.45). Путь без query; query не пишется (может содержать секреты).
func requestAttrs(r *http.Request, method httpconv.RequestMethodAttr, known bool, scheme, proto, route string) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, 10)
	attrs = append(attrs,
		semconv.HTTPRequestMethodKey.String(string(method)),
		semconv.URLPath(r.URL.Path),
		semconv.URLScheme(scheme),
		semconv.NetworkProtocolVersion(proto),
	)
	if !known {
		attrs = append(attrs, semconv.HTTPRequestMethodOriginal(r.Method))
	}
	if route != "" {
		attrs = append(attrs, semconv.HTTPRoute(route))
	}
	if host, port := splitHostPort(r.Host); host != "" {
		attrs = append(attrs, semconv.ServerAddress(host))
		if port > 0 {
			attrs = append(attrs, semconv.ServerPort(port))
		}
	}
	if ua := r.UserAgent(); ua != "" {
		attrs = append(attrs, semconv.UserAgentOriginal(ua))
	}
	if host, _ := splitHostPort(r.RemoteAddr); host != "" {
		attrs = append(attrs, semconv.ClientAddress(host))
	}
	return attrs
}

// protocolVersion — network.protocol.version: "1.0", "1.1", "2".
func protocolVersion(r *http.Request) string {
	if r.ProtoMajor >= 2 {
		return strconv.Itoa(r.ProtoMajor)
	}
	return strconv.Itoa(r.ProtoMajor) + "." + strconv.Itoa(r.ProtoMinor)
}

// splitHostPort делит "host[:port]"; без порта или с неверным портом — port 0.
func splitHostPort(hostport string) (host string, port int) {
	h, p, err := net.SplitHostPort(hostport)
	if err != nil {
		return strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]"), 0
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return h, 0
	}
	return h, n
}

// wrapResponse возвращает обёртку respwriter: уже созданную внешним звеном
// или новую. Обёртка на запрос одна.
func wrapResponse(w http.ResponseWriter) *respwriter.Writer {
	if rw, ok := w.(*respwriter.Writer); ok {
		return rw
	}
	return respwriter.Wrap(w)
}
