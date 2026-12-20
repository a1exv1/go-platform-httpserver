package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/a1exv1/go-platform-core/buildinfo"
	"github.com/a1exv1/go-platform-core/logx"
)

const accessLogMsg = "http request"

// logBuffer — потокобезопасный буфер для логов сервера.
type logBuffer struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	notify chan struct{} // сигнал о новой записи, ёмкость 1
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case b.notify <- struct{}{}:
	default:
	}
	return b.buf.Write(p) //nolint:wrapcheck // тест
}

// waitFor ждёт запись с сообщением msg: сервер пишет лог в своей горутине.
func (b *logBuffer) waitFor(t *testing.T, msg string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for len(b.find(t, msg)) == 0 {
		select {
		case <-b.notify:
		case <-ctx.Done():
			t.Fatalf("no %q record; log:\n%s", msg, b.String())
		}
	}
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// records разбирает JSON-записи лога.
func (b *logBuffer) records(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(b.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// find возвращает записи с сообщением msg.
func (b *logBuffer) find(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range b.records(t) {
		if r["msg"] == msg {
			out = append(out, r)
		}
	}
	return out
}

// accessRecord возвращает единственную запись access-log.
func (b *logBuffer) accessRecord(t *testing.T) map[string]any {
	t.Helper()
	recs := b.find(t, accessLogMsg)
	if len(recs) != 1 {
		t.Fatalf("access-log records = %d, want 1; log:\n%s", len(recs), b.String())
	}
	return recs[0]
}

// newTestLogger — логгер logx (JSON, уровень Debug) в буфер: как у сервиса,
// с request_id из ctx.
func newTestLogger() (*slog.Logger, *logBuffer) {
	buf := &logBuffer{notify: make(chan struct{}, 1)}
	l := logx.New(logx.Config{Level: slog.LevelDebug}, buildinfo.Info{Name: "test"}, logx.WithWriter(buf))
	return l, buf
}

func TestAccessLog(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		method    string
		target    string
		body      string
		handler   http.HandlerFunc
		wantLevel string
		wantCode  string
		wantErr   string
		want      map[string]any // дополнительные поля
	}{
		{
			name: "200 info", method: http.MethodGet, target: "/x?token=s",
			handler:   func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") },
			wantLevel: "INFO",
			want:      map[string]any{"status": 200.0, "response_size": 5.0, "path": "/x", "route": "/x"},
		},
		{
			name: "no write is 200", method: http.MethodGet, target: "/x",
			handler:   func(http.ResponseWriter, *http.Request) {},
			wantLevel: "INFO",
			want:      map[string]any{"status": 200.0, "response_size": 0.0},
		},
		{
			name: "404 warn", method: http.MethodGet, target: "/x",
			handler:   func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) },
			wantLevel: "WARN",
			want:      map[string]any{"status": 404.0},
		},
		{
			name: "unknown route", method: http.MethodGet, target: "/nope",
			wantLevel: "WARN",
			want:      map[string]any{"status": 404.0, "route": "", "path": "/nope"},
		},
		{
			name: "503 error", method: http.MethodGet, target: "/x",
			handler:   func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
			wantLevel: "ERROR",
			want:      map[string]any{"status": 503.0},
		},
		{
			name: "outcome status over 200", method: http.MethodGet, target: "/x",
			handler: func(w http.ResponseWriter, r *http.Request) {
				SetOutcome(r.Context(), Outcome{Status: 503, Code: "unavailable", Err: errors.New("db down")})
				_, _ = io.WriteString(w, "grpc")
			},
			wantLevel: "ERROR", wantCode: "unavailable", wantErr: "db down",
			want: map[string]any{"status": 200.0},
		},
		{
			name: "outcome level wins", method: http.MethodGet, target: "/x",
			handler: func(w http.ResponseWriter, r *http.Request) {
				SetOutcome(r.Context(), Outcome{Status: 501, Code: "unimplemented", Level: slog.LevelWarn})
				w.WriteHeader(http.StatusOK)
			},
			wantLevel: "WARN", wantCode: "unimplemented",
		},
		{
			name: "request size counts body read", method: http.MethodPost, target: "/x", body: "hello world",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusNoContent)
			},
			wantLevel: "INFO",
			want:      map[string]any{"status": 204.0, "request_size": 11.0, "method": "POST"},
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
			if tt.handler != nil {
				s.Handle("/x", tt.handler)
			}
			req := httptest.NewRequest(tt.method, tt.target, strings.NewReader(tt.body))
			req.Header.Set("User-Agent", "test-agent")
			req.Header.Set("Authorization", "Bearer secret-header")
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)

			r := buf.accessRecord(t)
			if r["level"] != tt.wantLevel {
				t.Errorf("level = %v, want %s", r["level"], tt.wantLevel)
			}
			for _, k := range []string{
				"method", "path", "route", "status", "duration", "request_size",
				"response_size", "remote_addr", "user_agent", "request_id",
			} {
				if _, ok := r[k]; !ok {
					t.Errorf("field %q missing in %v", k, r)
				}
			}
			if r["request_id"] != rec.Header().Get("X-Request-Id") {
				t.Errorf("request_id = %v, want %q", r["request_id"], rec.Header().Get("X-Request-Id"))
			}
			if r["user_agent"] != "test-agent" || r["remote_addr"] != req.RemoteAddr {
				t.Errorf("user_agent/remote_addr = %v/%v", r["user_agent"], r["remote_addr"])
			}
			if tt.wantCode == "" {
				if _, ok := r["code"]; ok {
					t.Errorf("code = %v, want absent", r["code"])
				}
			} else if r["code"] != tt.wantCode {
				t.Errorf("code = %v, want %s", r["code"], tt.wantCode)
			}
			if tt.wantErr == "" {
				if _, ok := r["err"]; ok {
					t.Errorf("err = %v, want absent", r["err"])
				}
			} else if r["err"] != tt.wantErr {
				t.Errorf("err = %v, want %s", r["err"], tt.wantErr)
			}
			if _, ok := r["client_request_id"]; ok {
				t.Error("client_request_id must be absent when not set")
			}
			for k, v := range tt.want {
				if r[k] != v {
					t.Errorf("%s = %#v, want %#v", k, r[k], v)
				}
			}
			line := buf.String()
			for _, leak := range []string{"token", "secret-header", "hello", "Authorization"} {
				if strings.Contains(line, leak) {
					t.Errorf("log contains %q:\n%s", leak, line)
				}
			}
		})
	}
}

func TestAccessLogClientRequestID(t *testing.T) {
	t.Parallel()

	logger, buf := newTestLogger()
	s, err := New(Config{}, WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/x", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// Звено telemetry (IgnoreRemoteContext) ставит поле в Task 8.
		st := stateFrom(r.Context())
		st.mu.Lock()
		st.clientRequestID = "client-1"
		st.mu.Unlock()
	}))
	s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
	if got := buf.accessRecord(t)["client_request_id"]; got != "client-1" {
		t.Errorf("client_request_id = %v, want client-1", got)
	}
}

// TestHandlerLogHasRequestID — запись обработчика через логгер с r.Context()
// получает request_id (logx.With в звене request-id работает насквозь).
func TestHandlerLogHasRequestID(t *testing.T) {
	t.Parallel()

	logger, buf := newTestLogger()
	s, err := New(Config{}, WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/x", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		logger.InfoContext(r.Context(), "handler event")
	}))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("X-Request-Id", "rid-42")
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)

	recs := buf.find(t, "handler event")
	if len(recs) != 1 {
		t.Fatalf("handler records = %d, want 1; log:\n%s", len(recs), buf.String())
	}
	if recs[0]["request_id"] != "rid-42" {
		t.Errorf("request_id = %v, want rid-42", recs[0]["request_id"])
	}
}

// TestOutcomeErrNotInResponse — Outcome.Err и значение паники не попадают
// клиенту ни в тело, ни в заголовки.
func TestOutcomeErrNotInResponse(t *testing.T) {
	t.Parallel()

	const secret = "secret-db-password"
	tests := []struct {
		name       string
		handler    http.HandlerFunc
		wantStatus int
	}{
		{
			name: "outcome 503",
			handler: func(w http.ResponseWriter, r *http.Request) {
				SetOutcome(r.Context(), Outcome{Status: 503, Code: "unavailable", Err: errors.New(secret)})
				w.WriteHeader(http.StatusServiceUnavailable)
			},
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name: "panic",
			handler: func(_ http.ResponseWriter, r *http.Request) {
				SetOutcome(r.Context(), Outcome{Err: errors.New(secret)})
				panic(secret)
			},
			wantStatus: http.StatusInternalServerError,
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
			s.Handle("/x", tt.handler)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if strings.Contains(rec.Body.String(), secret) || strings.Contains(fmt.Sprint(rec.Header()), secret) {
				t.Errorf("secret leaked: body=%q header=%v", rec.Body.String(), rec.Header())
			}
			if !strings.Contains(fmt.Sprint(buf.accessRecord(t)["err"]), secret) {
				t.Errorf("access-log err must carry the cause; log:\n%s", buf.String())
			}
		})
	}
}

// TestAccessLogReadFrom — io.Copy файла через всю цепочку (HTTP/1,
// Content-Length): тело целое, response_size верный.
func TestAccessLogReadFrom(t *testing.T) {
	t.Parallel()

	content := strings.Repeat("0123456789", 10_000)
	path := filepath.Join(t.TempDir(), "f.bin")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	base, buf := startLogged(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f, err := os.Open(path) //nolint:gosec // путь теста
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close() //nolint:errcheck // тест
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		if _, err := io.Copy(w, f); err != nil {
			t.Error(err)
		}
	}))

	resp, err := get(t.Context(), newClient(t, false), base+"/p")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // тест
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != content {
		t.Fatalf("body len=%d err=%v; want %d bytes intact", len(got), err, len(content))
	}
	buf.waitFor(t, accessLogMsg)
	if a := buf.accessRecord(t); a["response_size"] != float64(len(content)) || a["status"] != 200.0 {
		t.Errorf("response_size=%v status=%v; want %d 200", a["response_size"], a["status"], len(content))
	}
}

func TestTruncateField(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "short", in: "/v1/items", want: "/v1/items"},
		{name: "exactly limit", in: strings.Repeat("a", maxFieldBytes), want: strings.Repeat("a", maxFieldBytes)},
		{name: "ascii over limit", in: strings.Repeat("a", maxFieldBytes+1), want: strings.Repeat("a", maxFieldBytes-len(truncMark)) + truncMark},
		{
			// 2-байтовые руны: граница maxFieldBytes−3 = 509 попадает в середину
			// руны, обрезка отступает на начало руны.
			name: "multibyte boundary",
			in:   strings.Repeat("я", maxFieldBytes),
			want: strings.Repeat("я", (maxFieldBytes-len(truncMark))/2) + truncMark,
		},
		{
			// Путь "%ff…" после декодирования — байты 0xFF, не UTF-8: подряд
			// идущие неверные байты становятся одним U+FFFD (strings.ToValidUTF8).
			name: "invalid bytes",
			in:   "/" + strings.Repeat("\xff", 2000),
			want: "/\uFFFD",
		},
		{
			// Значение короче предела тоже исправляется: иначе обработчик
			// логов заменил бы каждый байт на U+FFFD (3 байта) и поле втрое
			// превысило бы предел.
			name: "500 bytes \\xff",
			in:   strings.Repeat("\xff", 500),
			want: "\uFFFD",
		},
		{
			// После замены значение длиннее предела: обрезка идёт по уже
			// исправленной строке.
			name: "short interleaved invalid bytes",
			in:   strings.Repeat("a\xff", 250),
			want: strings.Repeat("a\uFFFD", (maxFieldBytes-len(truncMark))/4) + "a" + truncMark,
		},
		{
			// Одни байты продолжения: отступ к началу руны не должен съесть
			// всё значение.
			name: "continuation bytes",
			in:   "a" + strings.Repeat("\x80", 2000),
			want: "a\uFFFD",
		},
		{
			// Оборванная руна прямо перед границей: в результат не попадает
			// ни её начало, ни замена, если та не помещается.
			name: "broken rune at boundary",
			in:   strings.Repeat("a", maxFieldBytes-len(truncMark)-1) + "\xe2\x82" + strings.Repeat("a", 100),
			want: strings.Repeat("a", maxFieldBytes-len(truncMark)-1) + truncMark,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := truncateField(tt.in)
			if got != tt.want {
				t.Errorf("truncateField = %q (%d bytes), want %q (%d bytes)", got, len(got), tt.want, len(tt.want))
			}
			if len(got) > maxFieldBytes || !utf8.ValidString(got) {
				t.Errorf("len = %d, valid UTF-8 = %v; want ≤ %d and valid", len(got), utf8.ValidString(got), maxFieldBytes)
			}
		})
	}
}

// TestAccessLogTruncatesLongFields: path и user_agent длиннее 512 байт
// обрезаются с пометкой: клиент не раздувает запись лога.
func TestAccessLogTruncatesLongFields(t *testing.T) {
	t.Parallel()

	logger, buf := newTestLogger()
	s, err := New(Config{}, WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	req := httptest.NewRequest(http.MethodGet, "/"+strings.Repeat("p", 2000), nil)
	req.Header.Set("User-Agent", strings.Repeat("u", 2000))
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)

	// Путь из байтов 0xFF (%ff): обработчик логов заменил бы каждый на U+FFFD
	// (3 байта), и запись вышла бы за предел.
	req = httptest.NewRequest(http.MethodGet, "/"+strings.Repeat("a%ff", 2000), nil)
	req.Header.Set("User-Agent", strings.Repeat("a\xff", 2000))
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)

	recs := buf.find(t, accessLogMsg)
	if len(recs) != 2 {
		t.Fatalf("access records = %d, want 2", len(recs))
	}
	for _, r := range recs {
		for _, k := range []string{"path", "user_agent"} {
			v, _ := r[k].(string)
			if len(v) > maxFieldBytes || !strings.HasSuffix(v, truncMark) || !utf8.ValidString(v) {
				t.Errorf("%s: %d bytes, suffix %q, valid %v; want ≤ %d bytes, valid, ending with %q",
					k, len(v), v[max(0, len(v)-8):], utf8.ValidString(v), maxFieldBytes, truncMark)
			}
		}
	}
}
