package httpserver

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
				MaxHeaderBytes:    4096,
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
