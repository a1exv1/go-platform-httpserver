package httpserver

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLongLivedSurvivesWriteTimeout(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		h2c       bool
		longLived bool
	}{
		{name: "http1 with LongLived", h2c: false, longLived: true},
		{name: "http1 without LongLived", h2c: false, longLived: false},
		{name: "h2c with LongLived", h2c: true, longLived: true},
		{name: "h2c without LongLived", h2c: true, longLived: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			more := make(chan struct{})
			var once sync.Once
			closeMore := func() { once.Do(func() { close(more) }) }
			t.Cleanup(closeMore)

			var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "first")
				http.NewResponseController(w).Flush() //nolint:errcheck,gosec // тест: сбой Flush виден клиенту
				<-more
				_, _ = io.WriteString(w, "second")
			})
			if tt.longLived {
				h = LongLived(h)
			}

			cfg := testConfig()
			cfg.WriteTimeout = 200 * time.Millisecond
			logger, buf := newTestLogger()
			s, err := New(cfg, quiet, WithLogger(logger))
			if err != nil {
				t.Fatal(err)
			}
			s.Handle("GET /stream", h)
			base := startServer(t, s)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = s.Stop(ctx)
			})

			resp, err := get(t.Context(), newClient(t, tt.h2c), base+"/stream")
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			defer resp.Body.Close() //nolint:errcheck // тест
			first := make([]byte, len("first"))
			if _, err := io.ReadFull(resp.Body, first); err != nil || string(first) != "first" {
				t.Fatalf("first chunk = %q, err=%v; want %q", first, err, "first")
			}

			// Единственное реальное ожидание: WriteTimeout сервера нельзя
			// подменить часами. 400 ms вдвое больше WriteTimeout 200 ms,
			// поэтому без LongLived дедлайн успевает сработать. Это
			// time.AfterFunc внутри сценария, а не time.Sleep.
			timer := time.AfterFunc(400*time.Millisecond, closeMore)
			defer timer.Stop()

			rest, err := io.ReadAll(resp.Body)
			if tt.longLived {
				if err != nil || string(rest) != "second" {
					t.Fatalf("rest = %q, err=%v; want %q", rest, err, "second")
				}
				// Запрос прошёл через всю цепочку: обёртки access-log и
				// recover не мешают ResponseController снять дедлайны.
				a := buf.accessRecord(t)
				if a["status"] != 200.0 || a["response_size"] != float64(len("firstsecond")) {
					t.Fatalf("access-log status=%v response_size=%v; want 200 %d", a["status"], a["response_size"], len("firstsecond"))
				}
				// Дедлайны сняты: записи об ошибке нет.
				if recs := buf.find(t, longLivedDeadlineMessage); len(recs) != 0 {
					t.Fatalf("deadline records = %v; want none", recs)
				}
				return
			}
			if err == nil {
				t.Fatalf("body read succeeded (%q); want an error from the expired WriteTimeout", rest)
			}
		})
	}
}

// TestLongLivedWithoutDeadlineSupport — ResponseWriter без дедлайнов
// (httptest.ResponseRecorder) не мешает обработчику выполниться.
func TestLongLivedWithoutDeadlineSupport(t *testing.T) {
	t.Parallel()

	called := false
	h := LongLived(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		_, _ = io.WriteString(w, "ok")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !called || rec.Body.String() != "ok" {
		t.Fatalf("called=%v body=%q; want handler to run", called, rec.Body.String())
	}
}

func TestStopping(t *testing.T) {
	t.Parallel()

	entered := make(chan struct{})
	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("GET /wait", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-Stopping(r.Context()):
			_, _ = io.WriteString(w, "stopping")
		case <-r.Context().Done():
		}
	}))
	base := startServer(t, s)

	type result struct {
		body string
		err  error
	}
	resc := make(chan result, 1)
	go func() {
		resp, err := get(context.Background(), newClient(t, false), base+"/wait")
		if err != nil {
			resc <- result{err: err}
			return
		}
		defer resp.Body.Close() //nolint:errcheck // тест
		b, err := io.ReadAll(resp.Body)
		resc <- result{body: string(b), err: err}
	}()
	waitEntered(t, entered)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if res := <-resc; res.err != nil || res.body != "stopping" {
		t.Fatalf("response = %q, err=%v; want %q", res.body, res.err, "stopping")
	}
}

func TestStoppingWithoutServer(t *testing.T) {
	t.Parallel()

	if ch := Stopping(context.Background()); ch != nil {
		t.Fatalf("Stopping(Background) = %v, want nil", ch)
	}
}

// deadlineFailWriter — ResponseWriter, у которого снятие дедлайнов
// завершается ошибкой (не http.ErrNotSupported).
type deadlineFailWriter struct {
	*httptest.ResponseRecorder
}

var errDeadline = errors.New("deadline: connection gone")

func (deadlineFailWriter) SetReadDeadline(time.Time) error  { return errDeadline }
func (deadlineFailWriter) SetWriteDeadline(time.Time) error { return errDeadline }

// TestLongLivedLogsDeadlineErrors: ошибка снятия дедлайнов видна в логе
// сервера (Debug, одна запись на запрос, с request_id), а запрос всё равно
// обслуживается.
func TestLongLivedLogsDeadlineErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		w       func() http.ResponseWriter
		wantErr string
	}{
		{
			name:    "not supported",
			w:       func() http.ResponseWriter { return httptest.NewRecorder() },
			wantErr: http.ErrNotSupported.Error(),
		},
		{
			name:    "deadline error",
			w:       func() http.ResponseWriter { return deadlineFailWriter{httptest.NewRecorder()} },
			wantErr: errDeadline.Error(),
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
			called := false
			s.Handle("/", LongLived(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })))
			s.Handler().ServeHTTP(tt.w(), httptest.NewRequest(http.MethodGet, "/", nil))

			if !called {
				t.Fatal("handler not called")
			}
			recs := buf.find(t, longLivedDeadlineMessage)
			if len(recs) != 1 {
				t.Fatalf("deadline records = %d, want 1; log:\n%s", len(recs), buf.String())
			}
			r := recs[0]
			if r["level"] != "DEBUG" {
				t.Errorf("level = %v, want DEBUG", r["level"])
			}
			for _, k := range []string{"read_err", "write_err"} {
				if v, _ := r[k].(string); !strings.Contains(v, tt.wantErr) {
					t.Errorf("%s = %q, want it to contain %q", k, v, tt.wantErr)
				}
			}
			if r["request_id"] == nil || r["request_id"] == "" {
				t.Errorf("request_id missing: %v", r)
			}
		})
	}
}
