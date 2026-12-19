package httpserver

import (
	"context"
	"io"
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
		wantErr string
	}{
		{
			name:    "plain panic",
			handler: func(http.ResponseWriter, *http.Request) { panic("boom") },
			wantErr: "panic: boom",
		},
		{
			name: "headers set but not sent",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", "42")
				panic("boom")
			},
			wantErr: "panic: boom",
		},
		{
			name:    "panic nil",
			handler: func(http.ResponseWriter, *http.Request) { panic(nil) }, //nolint:govet // проверяем panic(nil)
			wantErr: "panic: runtime error: panic called with nil argument",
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
			if a["err"] != tt.wantErr || a["status"] != 500.0 || a["level"] != "ERROR" {
				t.Errorf("access-log err=%v status=%v level=%v; want %q 500 ERROR", a["err"], a["status"], a["level"], tt.wantErr)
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
