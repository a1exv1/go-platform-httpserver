package httpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

const (
	remoteTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	remoteSpanID  = "00f067aa0ba902b7"
)

// otelEnv — SDK трассировки и метрик теста.
type otelEnv struct {
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
}

// options возвращает опции сервера на SDK теста. Сэмплер — умолчание SDK
// ParentBased(AlwaysSample): он учитывает sampled родителя.
func (e otelEnv) options() []Option {
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())),
		sdktrace.WithSpanProcessor(e.spans),
	)
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(e.reader))
	return []Option{WithTracerProvider(tp), WithMeterProvider(mp)}
}

func newOtelEnv() otelEnv {
	return otelEnv{spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
}

// onlySpan возвращает единственный завершённый спан.
func (e otelEnv) onlySpan(t *testing.T) sdktrace.ReadOnlySpan {
	t.Helper()
	ended := e.spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(ended))
	}
	return ended[0]
}

// metric возвращает метрику по имени или nil.
func (e otelEnv) metric(t *testing.T, name string) *metricdata.Metrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := e.reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for i := range sm.Metrics {
			if sm.Metrics[i].Name == name {
				return &sm.Metrics[i]
			}
		}
	}
	return nil
}

// spanAttrs — атрибуты спана картой.
func spanAttrs(s sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
	m := map[attribute.Key]attribute.Value{}
	for _, kv := range s.Attributes() {
		m[kv.Key] = kv.Value
	}
	return m
}

func setAttrs(set attribute.Set) map[attribute.Key]attribute.Value {
	m := map[attribute.Key]attribute.Value{}
	for _, kv := range set.ToSlice() {
		m[kv.Key] = kv.Value
	}
	return m
}

func TestSpanNameAndRoute(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		pattern    string
		method     string
		target     string
		wantName   string
		wantRoute  string // пусто — атрибута нет
		wantMethod string
		wantOrig   string // http.request.method_original; пусто — атрибута нет
		wantStatus int64
	}{
		{
			name: "HEAD on GET pattern", pattern: "GET api.local/files/{id}",
			method: http.MethodHead, target: "http://api.local/files/7",
			wantName: "HEAD /files/{id}", wantRoute: "/files/{id}", wantMethod: "HEAD", wantStatus: 200,
		},
		{
			name: "no route", pattern: "GET /files/{id}",
			method: http.MethodGet, target: "http://api.local/missing",
			wantName: "GET", wantMethod: "GET", wantStatus: 404,
		},
		{
			name: "unknown method", pattern: "/x",
			method: "PURGE", target: "http://api.local/x",
			wantName: "HTTP /x", wantRoute: "/x", wantMethod: "_OTHER", wantOrig: "PURGE", wantStatus: 200,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := newOtelEnv()
			s, err := New(Config{}, append(env.options(), quiet)...)
			if err != nil {
				t.Fatal(err)
			}
			s.Handle(tt.pattern, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			req := httptest.NewRequest(tt.method, tt.target, nil)
			req.Header.Set("User-Agent", "test-agent")
			s.Handler().ServeHTTP(httptest.NewRecorder(), req)

			span := env.onlySpan(t)
			if span.Name() != tt.wantName {
				t.Errorf("name = %q, want %q", span.Name(), tt.wantName)
			}
			if span.SpanKind() != trace.SpanKindServer {
				t.Errorf("kind = %v, want server", span.SpanKind())
			}
			a := spanAttrs(span)
			route, ok := a["http.route"]
			switch {
			case tt.wantRoute == "" && ok:
				t.Errorf("http.route = %q, want none", route.AsString())
			case tt.wantRoute != "" && route.AsString() != tt.wantRoute:
				t.Errorf("http.route = %q, want %q", route.AsString(), tt.wantRoute)
			}
			orig, ok := a["http.request.method_original"]
			switch {
			case tt.wantOrig == "" && ok:
				t.Errorf("method_original = %q, want none", orig.AsString())
			case tt.wantOrig != "" && orig.AsString() != tt.wantOrig:
				t.Errorf("method_original = %q, want %q", orig.AsString(), tt.wantOrig)
			}
			wantStr := map[attribute.Key]string{
				"http.request.method":      tt.wantMethod,
				"url.path":                 req.URL.Path,
				"url.scheme":               "http",
				"server.address":           "api.local",
				"network.protocol.version": "1.1",
				"user_agent.original":      "test-agent",
				"client.address":           "192.0.2.1",
			}
			for k, want := range wantStr {
				if got := a[k].AsString(); got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
			if got := a["http.response.status_code"].AsInt64(); got != tt.wantStatus {
				t.Errorf("status_code = %d, want %d", got, tt.wantStatus)
			}
			if _, ok := a["error.type"]; ok {
				t.Errorf("error.type = %q, want none", a["error.type"].AsString())
			}
		})
	}
}

func TestServerPortAttr(t *testing.T) {
	t.Parallel()

	env := newOtelEnv()
	s, err := New(Config{}, append(env.options(), quiet)...)
	if err != nil {
		t.Fatal(err)
	}
	s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://api.local:9090/", nil))

	a := spanAttrs(env.onlySpan(t))
	if got := a["server.address"].AsString(); got != "api.local" {
		t.Errorf("server.address = %q", got)
	}
	if got := a["server.port"].AsInt64(); got != 9090 {
		t.Errorf("server.port = %d, want 9090", got)
	}
}

func TestErrorType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		handler    http.HandlerFunc
		wantType   string // пусто — атрибута нет
		wantStatus codes.Code
	}{
		{
			name:     "200",
			handler:  func(http.ResponseWriter, *http.Request) {},
			wantType: "", wantStatus: codes.Unset,
		},
		{
			name:     "503",
			handler:  func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
			wantType: "503", wantStatus: codes.Error,
		},
		{
			name:     "404 is not error",
			handler:  func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) },
			wantType: "", wantStatus: codes.Unset,
		},
		{
			name: "outcome code on 200",
			handler: func(_ http.ResponseWriter, r *http.Request) {
				SetOutcome(r.Context(), Outcome{Status: http.StatusNotFound, Code: "not_found", Err: errors.New("secret")})
			},
			wantType: "not_found", wantStatus: codes.Unset,
		},
		{
			name: "outcome status 500 on 200",
			handler: func(_ http.ResponseWriter, r *http.Request) {
				SetOutcome(r.Context(), Outcome{Status: http.StatusInternalServerError, Err: errors.New("secret")})
			},
			wantType: "500", wantStatus: codes.Error,
		},
		{
			name: "outcome code with status 500",
			handler: func(_ http.ResponseWriter, r *http.Request) {
				SetOutcome(r.Context(), Outcome{Status: http.StatusInternalServerError, Code: "internal", Err: errors.New("secret")})
			},
			wantType: "internal", wantStatus: codes.Error,
		},
		{
			name:     "panic before headers",
			handler:  func(http.ResponseWriter, *http.Request) { panic("secret") },
			wantType: "500", wantStatus: codes.Error,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := newOtelEnv()
			s, err := New(Config{}, append(env.options(), quiet)...)
			if err != nil {
				t.Fatal(err)
			}
			s.Handle("/", tt.handler)
			s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

			span := env.onlySpan(t)
			if span.Status().Code != tt.wantStatus {
				t.Errorf("span status = %v, want %v", span.Status().Code, tt.wantStatus)
			}
			if span.Status().Description != "" {
				t.Errorf("span status description = %q, want empty", span.Status().Description)
			}
			if len(span.Events()) != 0 {
				t.Errorf("span events = %v, want none", span.Events())
			}
			got, ok := spanAttrs(span)["error.type"]
			if (tt.wantType != "") != ok || got.AsString() != tt.wantType {
				t.Errorf("span error.type = %q (set %v), want %q", got.AsString(), ok, tt.wantType)
			}

			m := env.metric(t, "http.server.request.duration")
			if m == nil {
				t.Fatal("no duration metric")
			}
			dps := m.Data.(metricdata.Histogram[float64]).DataPoints
			if len(dps) != 1 {
				t.Fatalf("data points = %d, want 1", len(dps))
			}
			got, ok = setAttrs(dps[0].Attributes)["error.type"]
			if (tt.wantType != "") != ok || got.AsString() != tt.wantType {
				t.Errorf("metric error.type = %q (set %v), want %q", got.AsString(), ok, tt.wantType)
			}
		})
	}
}

// TestErrorTypeAborted — обработчик оборвал ответ до заголовков
// (http.ErrAbortHandler): статуса нет, спан — ошибка.
func TestErrorTypeAborted(t *testing.T) {
	t.Parallel()

	env := newOtelEnv()
	s, err := New(Config{}, append(env.options(), quiet)...)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler { //nolint:errorlint // проверяем значение паники
				t.Errorf("panic = %v, want ErrAbortHandler", v)
			}
		}()
		s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()

	span := env.onlySpan(t)
	if span.Status().Code != codes.Error {
		t.Errorf("span status = %v, want Error", span.Status().Code)
	}
	a := spanAttrs(span)
	if got := a["error.type"].AsString(); got != "_OTHER" {
		t.Errorf("error.type = %q, want _OTHER", got)
	}
	if _, ok := a["http.response.status_code"]; ok {
		t.Errorf("status_code = %d, want none", a["http.response.status_code"].AsInt64())
	}
	m := env.metric(t, "http.server.active_requests")
	if m == nil {
		t.Fatal("http.server.active_requests not recorded")
	}
	dps := m.Data.(metricdata.Sum[int64]).DataPoints
	if len(dps) == 0 {
		t.Fatal("http.server.active_requests has no data points")
	}
	for _, dp := range dps {
		if dp.Value != 0 {
			t.Errorf("active_requests = %d after abort, want 0", dp.Value)
		}
	}
}

func TestMetrics(t *testing.T) {
	t.Parallel()

	env := newOtelEnv()
	s, err := New(Config{}, append(env.options(), quiet)...)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	s.Handle("GET /files/{id}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release
	}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/files/7", nil))
	}()

	<-entered
	activeValue := func() int64 {
		t.Helper()
		m := env.metric(t, "http.server.active_requests")
		if m == nil {
			t.Fatal("no active_requests metric")
		}
		dps := m.Data.(metricdata.Sum[int64]).DataPoints
		if len(dps) != 1 {
			t.Fatalf("active_requests data points = %d, want 1", len(dps))
		}
		a := setAttrs(dps[0].Attributes)
		if a["http.request.method"].AsString() != "GET" || a["url.scheme"].AsString() != "http" {
			t.Errorf("active_requests attrs = %v", a)
		}
		return dps[0].Value
	}
	if v := activeValue(); v != 1 {
		t.Errorf("active_requests during request = %d, want 1", v)
	}
	close(release)
	<-done
	if v := activeValue(); v != 0 {
		t.Errorf("active_requests after request = %d, want 0", v)
	}

	m := env.metric(t, "http.server.request.duration")
	if m == nil {
		t.Fatal("no duration metric")
	}
	if m.Unit != "s" {
		t.Errorf("unit = %q, want s", m.Unit)
	}
	dps := m.Data.(metricdata.Histogram[float64]).DataPoints
	if len(dps) != 1 {
		t.Fatalf("data points = %d, want 1", len(dps))
	}
	dp := dps[0]
	if !slices.Equal(dp.Bounds, durationBuckets) {
		t.Errorf("bounds = %v, want %v", dp.Bounds, durationBuckets)
	}
	if dp.Count != 1 {
		t.Errorf("count = %d, want 1", dp.Count)
	}
	a := setAttrs(dp.Attributes)
	want := map[attribute.Key]attribute.Value{
		"http.request.method":       attribute.StringValue("GET"),
		"http.route":                attribute.StringValue("/files/{id}"),
		"http.response.status_code": attribute.IntValue(200),
		"url.scheme":                attribute.StringValue("http"),
		"network.protocol.version":  attribute.StringValue("1.1"),
	}
	if len(a) != len(want) {
		t.Errorf("attrs = %v, want exactly %v", a, want)
	}
	for k, v := range want {
		if a[k] != v {
			t.Errorf("%s = %v, want %v", k, a[k].String(), v.String())
		}
	}
}

func TestTraceIDHeader(t *testing.T) {
	t.Parallel()

	t.Run("sdk", func(t *testing.T) {
		t.Parallel()

		env := newOtelEnv()
		s, err := New(Config{}, append(env.options(), quiet)...)
		if err != nil {
			t.Fatal(err)
		}
		var inHandler string
		s.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			inHandler = w.Header().Get("X-Trace-Id")
		}))
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

		want := env.onlySpan(t).SpanContext().TraceID().String()
		if got := rec.Result().Header.Get("X-Trace-Id"); got != want {
			t.Errorf("X-Trace-Id = %q, want %q", got, want)
		}
		if inHandler != want {
			t.Errorf("X-Trace-Id in handler = %q, want %q (set before next)", inHandler, want)
		}
	})
	t.Run("invalid span", func(t *testing.T) {
		t.Parallel()

		s, err := New(Config{}, quiet, WithTracerProvider(tracenoop.NewTracerProvider()))
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if got, ok := rec.Result().Header["X-Trace-Id"]; ok {
			t.Errorf("X-Trace-Id = %q, want none", got)
		}
	})
}

type tenantKey struct{}

// tenantPropagator — пропагатор сервиса: X-Tenant → значение в ctx.
type tenantPropagator struct{}

func (tenantPropagator) Inject(context.Context, propagation.TextMapCarrier) {}

func (tenantPropagator) Extract(ctx context.Context, c propagation.TextMapCarrier) context.Context {
	if v := c.Get("X-Tenant"); v != "" {
		return context.WithValue(ctx, tenantKey{}, v)
	}
	return ctx
}

func (tenantPropagator) Fields() []string { return []string{"X-Tenant"} }

func testPropagator() propagation.TextMapPropagator {
	return propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, tenantPropagator{})
}

func remoteRequest(flags string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Traceparent", "00-"+remoteTraceID+"-"+remoteSpanID+"-"+flags)
	req.Header.Set("X-Tenant", "t1")
	return req
}

func TestExtractCustomPropagator(t *testing.T) {
	t.Parallel()

	env := newOtelEnv()
	s, err := New(Config{}, append(env.options(), quiet, WithPropagator(testPropagator()))...)
	if err != nil {
		t.Fatal(err)
	}
	var tenant any
	s.Handle("/", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		tenant = r.Context().Value(tenantKey{})
	}))
	s.Handler().ServeHTTP(httptest.NewRecorder(), remoteRequest("01"))

	if tenant != "t1" {
		t.Errorf("tenant = %v, want t1", tenant)
	}
	span := env.onlySpan(t)
	if got := span.Parent().TraceID().String(); got != remoteTraceID {
		t.Errorf("parent trace = %s, want %s", got, remoteTraceID)
	}
	if got := span.Parent().SpanID().String(); got != remoteSpanID {
		t.Errorf("parent span = %s, want %s", got, remoteSpanID)
	}
	if !span.Parent().IsRemote() {
		t.Error("parent is not remote")
	}
}

// TestExtractSampledFlag — без IgnoreRemoteContext sampled=00 клиента
// действует: контроль к TestIgnoreRemoteContext.
func TestExtractSampledFlag(t *testing.T) {
	t.Parallel()

	env := newOtelEnv()
	s, err := New(Config{}, append(env.options(), quiet, WithPropagator(testPropagator()))...)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, remoteRequest("00"))
	if n := len(env.spans.Ended()); n != 0 {
		t.Errorf("ended spans = %d, want 0 (client sampled=00)", n)
	}
	if got := rec.Result().Header.Get("X-Trace-Id"); got != remoteTraceID {
		t.Errorf("X-Trace-Id = %q, want %q", got, remoteTraceID)
	}
}

func TestIgnoreRemoteContext(t *testing.T) {
	t.Parallel()

	env := newOtelEnv()
	logger, logs := newTestLogger()
	s, err := New(Config{IgnoreRemoteContext: true},
		append(env.options(), WithLogger(logger), WithPropagator(testPropagator()))...)
	if err != nil {
		t.Fatal(err)
	}
	var (
		tenant    any
		ctxTrace  string
		requestID string
	)
	s.Handle("/", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		tenant = r.Context().Value(tenantKey{})
		ctxTrace = trace.SpanContextFromContext(r.Context()).TraceID().String()
		requestID = RequestID(r.Context())
	}))
	req := remoteRequest("00")
	req.Header.Set("X-Request-Id", "client-1")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if tenant != nil {
		t.Errorf("tenant = %v, want none", tenant)
	}
	span := env.onlySpan(t) // sampled=00 клиента не действует
	if span.Parent().IsValid() {
		t.Errorf("parent = %v, want new root", span.Parent())
	}
	traceID := span.SpanContext().TraceID().String()
	if traceID == remoteTraceID || ctxTrace != traceID {
		t.Errorf("span trace = %s, ctx trace = %s, remote = %s", traceID, ctxTrace, remoteTraceID)
	}
	if got := rec.Result().Header.Get("X-Trace-Id"); got != traceID {
		t.Errorf("X-Trace-Id = %q, want %q", got, traceID)
	}
	links := span.Links()
	if len(links) != 1 {
		t.Fatalf("links = %d, want 1", len(links))
	}
	if l := links[0].SpanContext; l.TraceID().String() != remoteTraceID || l.SpanID().String() != remoteSpanID {
		t.Errorf("link = %s/%s, want %s/%s", l.TraceID(), l.SpanID(), remoteTraceID, remoteSpanID)
	}

	gotID := rec.Result().Header.Get("X-Request-Id")
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(gotID) || gotID != requestID {
		t.Errorf("X-Request-Id = %q, ctx = %q, want new hex id", gotID, requestID)
	}
	logs.waitFor(t, accessLogMsg)
	rec2 := logs.accessRecord(t)
	if rec2["client_request_id"] != "client-1" {
		t.Errorf("client_request_id = %v, want client-1", rec2["client_request_id"])
	}
	if rec2["request_id"] != gotID {
		t.Errorf("request_id = %v, want %q", rec2["request_id"], gotID)
	}
}

func TestIgnoreRemoteContextInvalid(t *testing.T) {
	t.Parallel()

	env := newOtelEnv()
	logger, logs := newTestLogger()
	s, err := New(Config{IgnoreRemoteContext: true}, append(env.options(), WithLogger(logger))...)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-Id", "bad id")
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)

	if links := env.onlySpan(t).Links(); len(links) != 0 {
		t.Errorf("links = %v, want none without traceparent", links)
	}
	logs.waitFor(t, accessLogMsg)
	if v, ok := logs.accessRecord(t)["client_request_id"]; ok {
		t.Errorf("client_request_id = %v, want none for invalid id", v)
	}
}

// failingMeter — метр, который не создаёт инструменты.
type failingMeter struct{ metricnoop.Meter }

var errInstrument = errors.New("instrument refused")

func (failingMeter) Float64Histogram(string, ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	return nil, errInstrument
}

func (failingMeter) Int64UpDownCounter(string, ...metric.Int64UpDownCounterOption) (metric.Int64UpDownCounter, error) {
	return nil, errInstrument
}

type failingMeterProvider struct{ metricnoop.MeterProvider }

func (failingMeterProvider) Meter(string, ...metric.MeterOption) metric.Meter { return failingMeter{} }

func TestMetricInstrumentError(t *testing.T) {
	t.Parallel()

	logger, logs := newTestLogger()
	s, err := New(Config{}, WithLogger(logger), WithMeterProvider(failingMeterProvider{}))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Errorf("response = %d %q", rec.Code, rec.Body.String())
	}
	recs := logs.find(t, telemetryInstrumentMessage)
	if len(recs) != 2 {
		t.Fatalf("instrument warnings = %d, want 2; log:\n%s", len(recs), logs.String())
	}
	for _, r := range recs {
		if r["level"] != "WARN" {
			t.Errorf("level = %v, want WARN", r["level"])
		}
	}
}

func TestSplitHostPortAndProto(t *testing.T) {
	t.Parallel()

	hosts := []struct {
		in       string
		wantHost string
		wantPort int
	}{
		{"api.local", "api.local", 0},
		{"api.local:8080", "api.local", 8080},
		{"[::1]:8080", "::1", 8080},
		{"[::1]", "::1", 0},
		{"api.local:0", "api.local", 0},
		{"api.local:x", "api.local", 0},
		{"", "", 0},
	}
	for _, tt := range hosts {
		if h, p := splitHostPort(tt.in); h != tt.wantHost || p != tt.wantPort {
			t.Errorf("splitHostPort(%q) = %q, %d; want %q, %d", tt.in, h, p, tt.wantHost, tt.wantPort)
		}
	}
	protos := []struct {
		major, minor int
		want         string
	}{{1, 0, "1.0"}, {1, 1, "1.1"}, {2, 0, "2"}}
	for _, tt := range protos {
		if got := protocolVersion(&http.Request{ProtoMajor: tt.major, ProtoMinor: tt.minor}); got != tt.want {
			t.Errorf("protocolVersion(%d.%d) = %q, want %q", tt.major, tt.minor, got, tt.want)
		}
	}
}

// TestTelemetryPanicAfterHeaders — паника после отправки заголовков: recover
// рвёт ответ (http.ErrAbortHandler), а telemetry всё равно завершает спан
// ошибкой, пишет длительность с error.type и возвращает active_requests к 0.
func TestTelemetryPanicAfterHeaders(t *testing.T) {
	t.Parallel()

	env := newOtelEnv()
	s, err := New(Config{}, append(env.options(), quiet)...)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "partial")
		panic("secret")
	}))
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler { //nolint:errorlint // проверяем значение паники
				t.Errorf("panic = %v, want ErrAbortHandler", v)
			}
		}()
		s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()

	span := env.onlySpan(t)
	if span.Status().Code != codes.Error || span.Status().Description != "" {
		t.Errorf("span status = %v %q, want Error without description", span.Status().Code, span.Status().Description)
	}
	a := spanAttrs(span)
	if got := a["error.type"].AsString(); got != "500" {
		t.Errorf("span error.type = %q, want 500", got)
	}
	if got := a["http.response.status_code"].AsInt64(); got != http.StatusOK {
		t.Errorf("span status_code = %d, want 200 (sent before the panic)", got)
	}

	m := env.metric(t, "http.server.request.duration")
	if m == nil {
		t.Fatal("no duration metric")
	}
	hdps := m.Data.(metricdata.Histogram[float64]).DataPoints
	if len(hdps) != 1 || hdps[0].Count != 1 {
		t.Fatalf("duration data points = %+v, want one with count 1", hdps)
	}
	if got := setAttrs(hdps[0].Attributes)["error.type"].AsString(); got != "500" {
		t.Errorf("metric error.type = %q, want 500", got)
	}

	am := env.metric(t, "http.server.active_requests")
	if am == nil {
		t.Fatal("http.server.active_requests not recorded")
	}
	for _, dp := range am.Data.(metricdata.Sum[int64]).DataPoints {
		if dp.Value != 0 {
			t.Errorf("active_requests = %d after panic, want 0", dp.Value)
		}
	}
}

// TestIgnoreRemoteContextBaggage — при IgnoreRemoteContext baggage клиента в
// контекст запроса не попадает; без него — попадает (контроль).
func TestIgnoreRemoteContextBaggage(t *testing.T) {
	t.Parallel()

	for _, ignore := range []bool{false, true} {
		t.Run(fmt.Sprintf("ignore=%v", ignore), func(t *testing.T) {
			t.Parallel()

			prop := propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})
			s, err := New(Config{IgnoreRemoteContext: ignore}, quiet, WithPropagator(prop))
			if err != nil {
				t.Fatal(err)
			}
			var got string
			s.Handle("/", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got = baggage.FromContext(r.Context()).Member("tenant").Value()
			}))
			req := remoteRequest("01")
			req.Header.Set("Baggage", "tenant=t1")
			s.Handler().ServeHTTP(httptest.NewRecorder(), req)

			want := "t1"
			if ignore {
				want = ""
			}
			if got != want {
				t.Errorf("baggage tenant = %q, want %q", got, want)
			}
		})
	}
}
