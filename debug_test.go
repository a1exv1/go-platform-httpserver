package httpserver

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/a1exv1/go-platform-core/health"
)

func newDebugForTest(t *testing.T, cfg Config, hl *health.Health, metrics http.Handler, opts ...Option) *Server {
	t.Helper()
	s, err := NewDebug(cfg, hl, metrics, append(opts, quiet)...)
	if err != nil {
		t.Fatalf("NewDebug: %v", err)
	}
	return s
}

func serveCode(h http.Handler, method, target string) (int, string) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, http.NoBody))
	return rec.Code, rec.Body.String()
}

func TestDebugProbes(t *testing.T) {
	t.Parallel()

	hl := health.New(health.WithLogger(slog.New(slog.DiscardHandler)))
	h := newDebugForTest(t, Config{}, hl, nil).Handler()

	check := func(path string, want int) {
		t.Helper()
		if got, _ := serveCode(h, http.MethodGet, path); got != want {
			t.Errorf("GET %s = %d, want %d", path, got, want)
		}
	}
	check("/livez", http.StatusOK)
	check("/readyz", http.StatusServiceUnavailable) // до MarkStarted
	check("/startupz", http.StatusServiceUnavailable)

	hl.MarkStarted()
	check("/livez", http.StatusOK)
	check("/readyz", http.StatusOK)
	check("/startupz", http.StatusOK)

	hl.MarkShuttingDown()
	check("/livez", http.StatusOK)
	check("/readyz", http.StatusServiceUnavailable)
	check("/startupz", http.StatusOK)

	// Пробы только GET.
	if got, _ := serveCode(h, http.MethodPost, "/livez"); got != http.StatusMethodNotAllowed {
		t.Errorf("POST /livez = %d, want 405", got)
	}
}

func TestDebugMetrics(t *testing.T) {
	t.Parallel()

	hl := health.New()
	t.Run("nil", func(t *testing.T) {
		t.Parallel()
		h := newDebugForTest(t, Config{}, hl, nil).Handler()
		if got, _ := serveCode(h, http.MethodGet, "/metrics"); got != http.StatusNotFound {
			t.Errorf("GET /metrics = %d, want 404", got)
		}
	})
	t.Run("handler", func(t *testing.T) {
		t.Parallel()
		m := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "metric 1\n") })
		h := newDebugForTest(t, Config{}, hl, m).Handler()
		code, body := serveCode(h, http.MethodGet, "/metrics")
		if code != http.StatusOK || body != "metric 1\n" {
			t.Errorf("GET /metrics = %d %q, want 200 \"metric 1\\n\"", code, body)
		}
	})
}

func TestDebugPprof(t *testing.T) {
	t.Parallel()

	h := newDebugForTest(t, Config{}, health.New(), nil).Handler()
	for _, path := range []string{
		"/debug/pprof/",
		"/debug/pprof/goroutine?debug=1",
		"/debug/pprof/cmdline",
		"/debug/pprof/symbol",
	} {
		if got, _ := serveCode(h, http.MethodGet, path); got != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, got)
		}
	}
}

func TestDebugProfileLongLived(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.WriteTimeout = 500 * time.Millisecond
	s := newDebugForTest(t, cfg, health.New(), nil)
	base := startServer(t, s)

	resp, err := get(t.Context(), newClient(t, false), base+"/debug/pprof/profile?seconds=1")
	if err != nil {
		t.Fatalf("GET profile: %v", err)
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	if err != nil {
		t.Fatalf("read profile (WriteTimeout 500ms, seconds=1): %v", err)
	}
	if resp.StatusCode != http.StatusOK || n == 0 {
		t.Errorf("profile = %d, %d bytes, want 200 and non-empty", resp.StatusCode, n)
	}
}

func TestNewDebugNilHealthPanics(t *testing.T) {
	t.Parallel()

	defer func() {
		if recover() == nil {
			t.Error("NewDebug(cfg, nil): want panic")
		}
	}()
	_, _ = NewDebug(Config{}, nil, nil)
}

func TestNewDebugInvalidConfig(t *testing.T) {
	t.Parallel()

	cfg := Config{MaxHeaderBytes: -1}
	s, err := NewDebug(cfg, health.New(), nil, quiet)
	if err == nil || s != nil {
		t.Fatalf("NewDebug = %v, %v, want nil and error", s, err)
	}
	if want := cfg.Validate().Error(); err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

func TestNewDebugDefaultAddr(t *testing.T) {
	t.Parallel()

	s := newDebugForTest(t, Config{}, health.New(), nil)
	if s.cfg.Addr != ":8081" {
		t.Errorf("Addr = %q, want :8081", s.cfg.Addr)
	}
}

func TestDebugNoAccessLogNoState(t *testing.T) {
	t.Parallel()

	l, buf := newTestLogger()
	hl := health.New(health.WithLogger(slog.New(slog.DiscardHandler)))
	s, err := NewDebug(Config{}, hl, nil, WithLogger(l),
		WithMiddleware(func(next http.Handler) http.Handler {
			t.Error("WithMiddleware must be ignored on debug server")
			return next
		}))
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/livez", http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /livez = %d", rec.Code)
	}
	for _, name := range []string{"X-Request-Id", "X-Trace-Id"} {
		if v := rec.Header().Get(name); v != "" {
			t.Errorf("header %s = %q, want none", name, v)
		}
	}
	if out := buf.String(); strings.TrimSpace(out) != "" {
		t.Errorf("debug request wrote log records:\n%s", out)
	}
}

func TestDebugRecover(t *testing.T) {
	t.Parallel()

	s := newDebugForTest(t, Config{}, health.New(), nil)
	s.Handle("GET /boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	if got, _ := serveCode(s.Handler(), http.MethodGet, "/boom"); got != http.StatusInternalServerError {
		t.Errorf("panic = %d, want 500", got)
	}
}

func TestDebugDrainNoop(t *testing.T) {
	t.Parallel()

	s := newDebugForTest(t, testConfig(), health.New(), nil)
	base := startServer(t, s)
	s.Drain()
	resp, err := get(t.Context(), newClient(t, false), base+"/livez")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Close || resp.Header.Get("Connection") == "close" {
		t.Error("Drain affected debug server: Connection: close")
	}
}

// Импорт net/http/pprof регистрирует обработчики на http.DefaultServeMux.
// Публичный сервер обслуживает только свой mux: pprof через него недоступен.
func TestPublicServerDoesNotServeDefaultServeMux(t *testing.T) {
	t.Parallel()

	const path = "/debug/pprof/"
	//nolint:forbidigo // предусловие теста: читаем DefaultServeMux, чтобы убедиться, что pprof на нём есть
	mux := http.DefaultServeMux
	if _, pattern := mux.Handler(httptest.NewRequest(http.MethodGet, path, http.NoBody)); pattern == "" {
		t.Fatalf("DefaultServeMux has no %s: test precondition (net/http/pprof import) broken", path)
	}

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	base := startServer(t, s)
	resp, err := get(t.Context(), newClient(t, false), base+path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("public GET %s = %d, want 404", path, resp.StatusCode)
	}
}

// TestDebugProbesHead — HEAD на пробы (шаблон "GET /…" ServeMux принимает и
// HEAD) отвечает тем же статусом, что GET, и без тела.
func TestDebugProbesHead(t *testing.T) {
	t.Parallel()

	hl := health.New(health.WithLogger(slog.New(slog.DiscardHandler)))
	s := newDebugForTest(t, testConfig(), hl, nil)
	base := startServer(t, s)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.Stop(ctx)
	})
	c := newClient(t, false)

	do := func(method, path string) (int, int) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close() //nolint:errcheck // тест
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("%s %s body: %v", method, path, err)
		}
		return resp.StatusCode, len(b)
	}
	check := func() {
		t.Helper()
		for _, path := range []string{"/livez", "/readyz", "/startupz"} {
			getCode, _ := do(http.MethodGet, path)
			headCode, n := do(http.MethodHead, path)
			if headCode != getCode || n != 0 {
				t.Errorf("HEAD %s = %d with %d body bytes; want %d (as GET) and no body", path, headCode, n, getCode)
			}
		}
	}
	check() // до MarkStarted: readyz и startupz — 503
	hl.MarkStarted()
	check()

	// Клиент net/http тело ответа на HEAD не читает вовсе: на проводе
	// после заголовков ничего нет.
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", s.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // тест
	if _, err := io.WriteString(conn, "HEAD /readyz HTTP/1.1\r\nHost: probe\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), "HTTP/1.1 200 ") || !strings.HasSuffix(string(raw), "\r\n\r\n") {
		t.Errorf("raw HEAD response = %q; want 200 and nothing after headers", raw)
	}
}
