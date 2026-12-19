package httpserver

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const panicMsg = "http handler panic"

func TestRecoverBeforeHeaders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handler http.HandlerFunc
		// wantErr — подстрока err в access-log после префикса "panic: ".
		// Текст *runtime.PanicNilError зависит от версии Go: в 1.27 он
		// начинается с "runtime error: ", в 1.26 — нет.
		wantErr string
	}{
		{
			name:    "plain panic",
			handler: func(http.ResponseWriter, *http.Request) { panic("boom") },
			wantErr: "boom",
		},
		{
			name: "headers set but not sent",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", "42")
				panic("boom")
			},
			wantErr: "boom",
		},
		{
			name:    "panic nil",
			handler: func(http.ResponseWriter, *http.Request) { panic(nil) }, //nolint:govet // проверяем panic(nil)
			wantErr: "panic called with nil argument",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			logger, buf := newTestLogger()
			s, err := New(Config{}, WithLogger(logger))
			if err != nil {
				t.Fatal(err)
			}
			s.Handle("/p", tt.handler)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p", nil))

			if rec.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", rec.Code)
			}
			if rec.Body.Len() != 0 {
				t.Errorf("body = %q, want empty", rec.Body.String())
			}
			for _, h := range []string{"Content-Type", "Content-Length"} {
				if v := rec.Header().Get(h); v != "" {
					t.Errorf("%s = %q, want removed", h, v)
				}
			}
			if rec.Header().Get("X-Request-Id") == "" {
				t.Error("X-Request-Id must survive the panic response")
			}
			assertPanicLogged(t, buf, rec.Header().Get("X-Request-Id"))

			a := buf.accessRecord(t)
			gotErr, _ := a["err"].(string)
			if !strings.HasPrefix(gotErr, "panic: ") || !strings.Contains(gotErr, tt.wantErr) {
				t.Errorf("access-log err = %q, want prefix %q containing %q", gotErr, "panic: ", tt.wantErr)
			}
			if a["status"] != 500.0 || a["level"] != "ERROR" {
				t.Errorf("access-log status=%v level=%v; want 500 ERROR", a["status"], a["level"])
			}
		})
	}
}

// assertPanicLogged — ровно одна запись Error со стеком и request_id.
func assertPanicLogged(t *testing.T, buf *logBuffer, requestID string) {
	t.Helper()
	recs := buf.find(t, panicMsg)
	if len(recs) != 1 {
		t.Fatalf("panic records = %d, want 1; log:\n%s", len(recs), buf.String())
	}
	r := recs[0]
	if r["level"] != "ERROR" {
		t.Errorf("panic record level = %v, want ERROR", r["level"])
	}
	stack, _ := r["stack"].(string)
	if !strings.Contains(stack, "recover_test.go") {
		t.Errorf("stack does not point to the handler:\n%s", stack)
	}
	if requestID != "" && r["request_id"] != requestID {
		t.Errorf("panic record request_id = %v, want %q", r["request_id"], requestID)
	}
}

// startLogged запускает сервер с логгером в буфер и обработчиком на /p.
func startLogged(t *testing.T, h http.Handler) (base string, buf *logBuffer) {
	t.Helper()
	logger, buf := newTestLogger()
	s, err := New(testConfig(), WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/p", h)
	base = startServer(t, s)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.Stop(ctx)
	})
	return base, buf
}

// readAborted делает запрос и проверяет, что заголовки 200 пришли, а чтение
// тела оборвалось (HTTP/1 — разрыв соединения, h2c — RST_STREAM).
func readAborted(t *testing.T, h2c bool, url string) string {
	t.Helper()
	resp, err := get(t.Context(), newClient(t, h2c), url)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // тест
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err == nil {
		t.Fatalf("body read succeeded (%q); want an aborted response", b)
	}
	return resp.Header.Get("X-Request-Id")
}

func TestRecoverAfterHeaders(t *testing.T) {
	t.Parallel()

	for _, h2c := range []bool{false, true} {
		t.Run(protoName(h2c), func(t *testing.T) {
			t.Parallel()

			base, buf := startLogged(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "partial")
				http.NewResponseController(w).Flush() //nolint:errcheck,gosec // тест: сбой Flush виден клиенту
				panic("boom")
			}))
			rid := readAborted(t, h2c, base+"/p")

			assertPanicLogged(t, buf, rid)
			a := buf.accessRecord(t)
			if a["err"] != "panic: boom" || a["status"] != 200.0 || a["level"] != "ERROR" {
				t.Errorf("access-log err=%v status=%v level=%v; want panic: boom 200 ERROR", a["err"], a["status"], a["level"])
			}
		})
	}
}

func TestRecoverAbortHandler(t *testing.T) {
	t.Parallel()

	for _, h2c := range []bool{false, true} {
		t.Run(protoName(h2c), func(t *testing.T) {
			t.Parallel()

			base, buf := startLogged(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "partial")
				http.NewResponseController(w).Flush() //nolint:errcheck,gosec // тест: сбой Flush виден клиенту
				panic(http.ErrAbortHandler)
			}))
			readAborted(t, h2c, base+"/p")

			if recs := buf.find(t, panicMsg); len(recs) != 0 {
				t.Errorf("ErrAbortHandler must not log a stack; log:\n%s", buf.String())
			}
			if strings.Contains(buf.String(), `"stack"`) {
				t.Errorf("stack logged:\n%s", buf.String())
			}
			if a := buf.accessRecord(t); a["err"] != http.ErrAbortHandler.Error() {
				t.Errorf("access-log err = %v, want %q", a["err"], http.ErrAbortHandler.Error())
			}
		})
	}
}

// TestRecoverWithoutAccessLog — recover работает и без внешней обёртки
// access-log (debug-сервер: цепочка только из recover).
func TestRecoverWithoutAccessLog(t *testing.T) {
	t.Parallel()

	logger, buf := newTestLogger()
	s, err := New(Config{}, WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	h := s.recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p", nil))
	if rec.Code != http.StatusInternalServerError || rec.Body.Len() != 0 {
		t.Errorf("status=%d body=%q, want 500 empty", rec.Code, rec.Body.String())
	}
	assertPanicLogged(t, buf, "")
}

func protoName(h2c bool) string {
	if h2c {
		return "h2c"
	}
	return "http1"
}

// serveRepanic вызывает цепочку и возвращает значение паники, вышедшей из
// неё (net/http обработал бы его сам).
func serveRepanic(h http.Handler, w http.ResponseWriter, r *http.Request) (v any) {
	defer func() { v = recover() }()
	h.ServeHTTP(w, r)
	return nil
}

// TestRecoverAfterHeadersOutcome — после заголовков итог получает Status 500 и
// Level Error: телеметрия пометит спан ошибкой.
func TestRecoverAfterHeadersOutcome(t *testing.T) {
	t.Parallel()

	var st *requestState
	logger, buf := newTestLogger()
	s, err := New(Config{}, WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/p", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st = stateFrom(r.Context())
		SetOutcome(r.Context(), Outcome{Code: "stale", Level: slog.LevelInfo})
		_, _ = io.WriteString(w, "partial")
		panic("boom")
	}))
	v := serveRepanic(s.Handler(), httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/p", nil))
	if v != http.ErrAbortHandler { //nolint:errorlint // сравниваем значение паники
		t.Fatalf("panic = %v, want http.ErrAbortHandler", v)
	}
	o := st.outcome
	if o.Status != http.StatusInternalServerError || o.Level != slog.LevelError || o.Code != "" || o.Err == nil {
		t.Errorf("outcome = %+v, want Status 500, Level Error, no Code, Err set", o)
	}
	if a := buf.accessRecord(t); a["level"] != "ERROR" || a["status"] != 200.0 {
		t.Errorf("access-log level=%v status=%v; want ERROR 200", a["level"], a["status"])
	}
}

// TestRecoverAbortBeforeHeaders — ErrAbortHandler до заголовков: ответа нет,
// access-log пишет status 0 с уровнем Warn.
func TestRecoverAbortBeforeHeaders(t *testing.T) {
	t.Parallel()

	logger, buf := newTestLogger()
	s, err := New(Config{}, WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/p", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	v := serveRepanic(s.Handler(), httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/p", nil))
	if v != http.ErrAbortHandler { //nolint:errorlint // сравниваем значение паники
		t.Fatalf("panic = %v, want http.ErrAbortHandler", v)
	}
	if a := buf.accessRecord(t); a["status"] != 0.0 || a["level"] != "WARN" {
		t.Errorf("access-log status=%v level=%v; want 0 WARN", a["status"], a["level"])
	}
	if len(buf.find(t, panicMsg)) != 0 {
		t.Error("ErrAbortHandler must not log a stack")
	}
}

// TestRecoverPanicInMiddleware — паника в звене WithMiddleware: 500, стек.
func TestRecoverPanicInMiddleware(t *testing.T) {
	t.Parallel()

	mw := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("auth boom") })
	}
	logger, buf := newTestLogger()
	s, err := New(Config{}, WithLogger(logger), WithMiddleware(mw))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/p", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("handler must not run") }))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p", nil))
	if rec.Code != http.StatusInternalServerError || rec.Body.Len() != 0 {
		t.Errorf("status=%d body=%q, want 500 empty", rec.Code, rec.Body.String())
	}
	assertPanicLogged(t, buf, rec.Header().Get("X-Request-Id"))
	if a := buf.accessRecord(t); a["err"] != "panic: auth boom" {
		t.Errorf("access-log err = %v, want panic: auth boom", a["err"])
	}
}

// TestRecoverAfterHijack — паника после Hijack: recover не зовёт
// WriteHeader(500) на захваченном соединении, access-log пишет 101.
func TestRecoverAfterHijack(t *testing.T) {
	t.Parallel()

	base, buf := startLogged(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close() //nolint:errcheck // тест
		_, _ = brw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
		_ = brw.Flush()
		panic("boom")
	}))
	resp, err := get(t.Context(), newClient(t, false), base+"/p")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // тест
	if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "ok" {
		t.Fatalf("body=%q err=%v; want ok", b, err)
	}
	buf.waitFor(t, accessLogMsg)

	assertPanicLogged(t, buf, "")
	if strings.Contains(buf.String(), "hijacked") {
		t.Errorf("WriteHeader called on hijacked connection:\n%s", buf.String())
	}
	if a := buf.accessRecord(t); a["status"] != 101.0 {
		t.Errorf("access-log status = %v, want 101", a["status"])
	}
}

// TestRecoverDropsHandlerHeaders: пустой 500 после паники до заголовков не
// несёт заголовков обработчика (cookie, редирект, кеш), но сохраняет
// платформенные: X-Request-Id, X-Trace-Id, CORS, Vary, Connection.
func TestRecoverDropsHandlerHeaders(t *testing.T) {
	t.Parallel()

	env := newOtelEnv() // X-Trace-Id ставится только при записываемом спане
	s, err := New(Config{CORS: CORSConfig{AllowedOrigins: []string{"https://app.example"}}}, append(env.options(), quiet)...)
	if err != nil {
		t.Fatal(err)
	}
	dropped := []string{"Set-Cookie", "Location", "Cache-Control", "Etag", "Content-Disposition", "X-Custom"}
	s.Handle("/p", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		h.Set("Set-Cookie", "session=secret")
		h.Set("Location", "/elsewhere")
		h.Set("Cache-Control", "public, max-age=3600")
		h.Set("ETag", `"v1"`)
		h.Set("Content-Disposition", "attachment")
		h.Set("X-Custom", "1")
		panic("boom")
	}))
	s.draining.Store(true) // звено state ставит Connection: close
	req := httptest.NewRequest(http.MethodGet, "/p", nil)
	req.Header.Set("Origin", "https://app.example")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	for _, h := range dropped {
		if v := rec.Header().Values(h); len(v) != 0 {
			t.Errorf("%s = %q, want removed", h, v)
		}
	}
	for _, h := range []string{"X-Request-Id", "X-Trace-Id", "Access-Control-Allow-Origin", "Vary", "Connection"} {
		if rec.Header().Get(h) == "" {
			t.Errorf("%s missing, want kept", h)
		}
	}
}
