package httpserver

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestNewInvalidConfig(t *testing.T) {
	t.Parallel()

	cfg := Config{ReadHeaderTimeout: -1}
	s, err := New(cfg, quiet)
	if err == nil {
		t.Fatal("New: want error, got nil")
	}
	if s != nil {
		t.Error("New with error returned non-nil Server")
	}
	if want := cfg.Validate().Error(); err.Error() != want {
		t.Errorf("New error = %q, want Validate error %q", err, want)
	}
}

func TestAddrBeforeStart(t *testing.T) {
	t.Parallel()

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	if s.Addr() != nil {
		t.Errorf("Addr before Start = %v, want nil", s.Addr())
	}
}

func TestHandlerServesMux(t *testing.T) {
	t.Parallel()

	s, err := New(Config{}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("GET /ok", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))

	tests := []struct {
		path string
		want int
	}{
		{path: "/ok", want: http.StatusTeapot},
		{path: "/missing", want: http.StatusNotFound},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, http.NoBody))
		if rec.Code != tt.want {
			t.Errorf("GET %s = %d, want %d", tt.path, rec.Code, tt.want)
		}
	}
}

func TestHTTPServerSettings(t *testing.T) {
	t.Parallel()

	type settings struct {
		Addr              string
		ReadHeaderTimeout time.Duration
		ReadTimeout       time.Duration
		WriteTimeout      time.Duration
		IdleTimeout       time.Duration
		MaxHeaderBytes    int
	}
	log := slog.New(slog.DiscardHandler)
	tests := []struct {
		name string
		cfg  Config
		want settings
	}{
		{
			name: "defaults",
			cfg:  Config{},
			want: settings{
				Addr:              ":8080",
				ReadHeaderTimeout: 5 * time.Second,
				ReadTimeout:       30 * time.Second,
				WriteTimeout:      60 * time.Second,
				IdleTimeout:       120 * time.Second,
				MaxHeaderBytes:    1 << 20,
			},
		},
		{
			name: "negative disables",
			cfg:  Config{Addr: "127.0.0.1:0", ReadTimeout: -1, WriteTimeout: -1, IdleTimeout: -1, MaxHeaderBytes: 4096},
			want: settings{
				Addr:              "127.0.0.1:0",
				ReadHeaderTimeout: 5 * time.Second,
				IdleTimeout:       -1, // не 0: ноль net/http заменил бы на ReadTimeout
				MaxHeaderBytes:    4096,
			},
		},
		{
			// Только IdleTimeout < 0 при умолчании ReadTimeout: таймаута
			// простоя нет, а не 30s от ReadTimeout.
			name: "negative idle only",
			cfg:  Config{IdleTimeout: -1},
			want: settings{
				Addr:              ":8080",
				ReadHeaderTimeout: 5 * time.Second,
				ReadTimeout:       30 * time.Second,
				WriteTimeout:      60 * time.Second,
				IdleTimeout:       -1,
				MaxHeaderBytes:    1 << 20,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s, err := New(tt.cfg, WithLogger(log))
			if err != nil {
				t.Fatal(err)
			}
			got := s.newHTTPServer()
			gotSettings := settings{
				Addr:              got.Addr,
				ReadHeaderTimeout: got.ReadHeaderTimeout,
				ReadTimeout:       got.ReadTimeout,
				WriteTimeout:      got.WriteTimeout,
				IdleTimeout:       got.IdleTimeout,
				MaxHeaderBytes:    got.MaxHeaderBytes,
			}
			if gotSettings != tt.want {
				t.Errorf("http.Server settings = %+v, want %+v", gotSettings, tt.want)
			}
			if p := got.Protocols; p == nil || !p.HTTP1() || !p.UnencryptedHTTP2() || p.HTTP2() {
				t.Errorf("Protocols = %v, want HTTP1 and UnencryptedHTTP2", p)
			}
			if got.BaseContext == nil || got.BaseContext(nil) != s.baseCtx {
				t.Error("BaseContext must return the server context")
			}
			if got.ErrorLog == nil {
				t.Fatal("ErrorLog is nil")
			}
		})
	}
}

func TestErrorLogGoesToLogger(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	s, err := New(Config{}, WithLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	s.newHTTPServer().ErrorLog.Print("boom")
	if out := buf.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "boom") {
		t.Errorf("ErrorLog output = %q, want WARN record with boom", out)
	}
}

func TestWithLoggerNil(t *testing.T) {
	t.Parallel()

	s, err := New(Config{}, quiet, WithLogger(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s.opts.logger == nil {
		t.Error("WithLogger(nil): logger is nil, want slog.Default()")
	}
}

func TestBaseContextCanceledByStopOnly(t *testing.T) {
	t.Parallel()

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	startCtx, cancel := context.WithCancel(t.Context())
	if err := s.Start(startCtx); err != nil {
		t.Fatal(err)
	}
	cancel()
	if s.baseCtx.Err() != nil {
		t.Error("BaseContext canceled together with Start ctx")
	}
	if err := s.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.baseCtx.Err() == nil {
		t.Error("BaseContext not canceled after Stop")
	}
}

// TestIdleTimeoutNegativeKeepsConnection — поведение: при IdleTimeout < 0 и
// коротком ReadTimeout простаивающее соединение HTTP/1 не закрывается по
// ReadTimeout (запасной вариант net/http для IdleTimeout == 0).
func TestIdleTimeoutNegativeKeepsConnection(t *testing.T) {
	t.Parallel()

	const readTimeout = 50 * time.Millisecond
	s, err := New(Config{Addr: "127.0.0.1:0", ReadTimeout: readTimeout, IdleTimeout: -1}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("GET /ok", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	startServer(t, s)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.Stop(ctx)
	})

	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", s.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET /ok HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	// Ждём вшестеро дольше ReadTimeout: сервер не должен закрыть соединение,
	// поэтому чтение кончается нашим дедлайном, а не EOF.
	if err := conn.SetReadDeadline(time.Now().Add(6 * readTimeout)); err != nil {
		t.Fatal(err)
	}
	_, err = br.ReadByte()
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("idle read = %v, want client deadline timeout (server must keep the connection)", err)
	}
}

// TestSuperfluousWriteHeaderNamesCaller: повторный WriteHeader не доходит до
// net/http (иначе его предупреждение указало бы на обёртку respwriter), а
// пишется одной записью Warn с местом вызова в коде обработчика.
func TestSuperfluousWriteHeaderNamesCaller(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		h2c   bool
		error bool // повторный вызов через http.Error: кадры net/http пропускаются
	}{
		{name: "http1"},
		{name: "h2c", h2c: true},
		{name: "http1 via http.Error", error: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			logger, buf := newTestLogger()
			s, err := New(testConfig(), WithLogger(logger))
			if err != nil {
				t.Fatal(err)
			}
			// nextLine — «файл:строка» строки, следующей за вызовом nextLine.
			nextLine := func() string {
				_, file, line, _ := runtime.Caller(1)
				return fmt.Sprintf("%s:%d", filepath.Base(file), line+1)
			}
			callers := make(chan string, 1)
			s.Handle("GET /x", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusAccepted)
				if tt.error {
					callers <- nextLine()
					http.Error(w, "boom", http.StatusInternalServerError)
				} else {
					callers <- nextLine()
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			base := startServer(t, s)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = s.Stop(ctx)
			})

			resp, err := get(t.Context(), newClient(t, tt.h2c), base+"/x")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusAccepted {
				t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusAccepted)
			}
			buf.waitFor(t, accessLogMsg)

			var found []map[string]any
			for _, r := range buf.records(t) {
				if msg, _ := r["msg"].(string); strings.Contains(msg, "superfluous") {
					found = append(found, r)
				}
			}
			if len(found) != 1 {
				t.Fatalf("superfluous records = %d, want 1; log:\n%s", len(found), buf.String())
			}
			wantCaller := <-callers
			rec := fmt.Sprint(found[0])
			if !strings.Contains(rec, wantCaller) || strings.Contains(rec, "respwriter") {
				t.Errorf("record %s: want caller %s, not respwriter", rec, wantCaller)
			}
			if found[0]["level"] != "WARN" || found[0]["request_id"] == nil {
				t.Errorf("record %s: want level WARN with request_id", rec)
			}
		})
	}
}
