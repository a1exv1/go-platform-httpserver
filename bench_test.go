package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// benchWriter — ResponseWriter без накопления тела: в замер попадают
// аллокации цепочки, а не буфера httptest.ResponseRecorder.
type benchWriter struct {
	h      http.Header
	status int
}

func (w *benchWriter) Header() http.Header  { return w.h }
func (w *benchWriter) WriteHeader(code int) { w.status = code }

func (w *benchWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return len(b), nil
}

// BenchmarkChain — вся цепочка публичного сервера (state, telemetry на noop
// провайдерах, request-id, access-log в DiscardHandler, recover, CORS) и
// простой обработчик GET. Числа не проверяются: бенчмарк для сравнения версий.
func BenchmarkChain(b *testing.B) {
	cfg := Config{CORS: CORSConfig{AllowedOrigins: []string{corsOrigin}}}
	s, err := New(cfg, quiet,
		WithTracerProvider(tracenoop.NewTracerProvider()),
		WithMeterProvider(metricnoop.NewMeterProvider()),
	)
	if err != nil {
		b.Fatal(err)
	}
	body := []byte("ok")
	s.Handle("GET /items/{id}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(body)
	}))
	h := s.Handler()
	r := httptest.NewRequest(http.MethodGet, "/items/42", http.NoBody)
	r.Header.Set("Origin", corsOrigin)
	w := &benchWriter{}

	b.ReportAllocs()
	for b.Loop() {
		w.h = make(http.Header, 8)
		w.status = 0
		h.ServeHTTP(w, r)
	}
	if w.status != http.StatusOK {
		b.Fatalf("status = %d, want 200", w.status)
	}
}
