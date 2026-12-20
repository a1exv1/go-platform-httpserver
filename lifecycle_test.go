package httpserver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a1exv1/go-platform-core/lifecycle"
)

var (
	_ lifecycle.Component = (*Server)(nil)
	_ lifecycle.Failer    = (*Server)(nil)
)

// quiet — логгер-заглушка для тестов, которые не проверяют записи: иначе
// access-log пишет в slog.Default и засоряет вывод тестов.
var quiet = WithLogger(slog.New(slog.DiscardHandler))

// testConfig — конфиг на свободном порту петли.
func testConfig() Config {
	return Config{Addr: "127.0.0.1:0"}
}

// newClient — клиент нужного протокола: HTTP/1.1 или h2c.
func newClient(t *testing.T, h2c bool) *http.Client {
	t.Helper()
	var p http.Protocols
	if h2c {
		p.SetUnencryptedHTTP2(true)
	} else {
		p.SetHTTP1(true)
	}
	tr := &http.Transport{Protocols: &p}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func get(ctx context.Context, c *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	return c.Do(req)
}

func startServer(t *testing.T, s *Server) string {
	t.Helper()
	if err := s.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return "http://" + s.Addr().String()
}

func TestServeAndStop(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		h2c   bool
		proto int
	}{
		{name: "http1", h2c: false, proto: 1},
		{name: "h2c", h2c: true, proto: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s, err := New(testConfig(), quiet)
			if err != nil {
				t.Fatal(err)
			}
			s.Handle("GET /ok", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "ok")
			}))
			base := startServer(t, s)

			resp, err := get(t.Context(), newClient(t, tt.h2c), base+"/ok")
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || string(body) != "ok" {
				t.Fatalf("got %d %q, want 200 ok", resp.StatusCode, body)
			}
			if resp.ProtoMajor != tt.proto {
				t.Errorf("ProtoMajor = %d, want %d", resp.ProtoMajor, tt.proto)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := s.Stop(ctx); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if err := s.Stop(ctx); err != nil {
				t.Fatalf("second Stop: %v", err)
			}
		})
	}
}

func TestStartBusyPort(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	s, err := New(Config{Addr: ln.Addr().String()}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(t.Context()); err == nil {
		t.Fatal("Start on busy port: want error, got nil")
	}
	if s.Addr() != nil {
		t.Errorf("Addr after failed Start = %v, want nil", s.Addr())
	}
}

// TestStartCanceledContext: ctx уже отменён или истёк — Start не открывает
// порт и возвращает ctx.Err() в цепочке (контракт lifecycle.Component). Сервер
// не считается запущенным: Start с живым ctx затем проходит.
func TestStartCanceledContext(t *testing.T) {
	t.Parallel()

	expired, cancelExpired := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancelExpired()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name string
		ctx  context.Context //nolint:containedctx // таблица контекстов
		want error
	}{
		{name: "canceled", ctx: canceled, want: context.Canceled},
		{name: "deadline exceeded", ctx: expired, want: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s, err := New(testConfig(), quiet)
			if err != nil {
				t.Fatal(err)
			}
			listened := false
			listen := s.listen
			s.listen = func(ctx context.Context, network, addr string) (net.Listener, error) {
				listened = true
				return listen(ctx, network, addr)
			}
			if err := s.Start(tt.ctx); !errors.Is(err, tt.want) {
				t.Fatalf("Start = %v, want %v", err, tt.want)
			}
			if listened || s.Addr() != nil {
				t.Fatalf("Start with done ctx opened a port (listened=%v, Addr=%v)", listened, s.Addr())
			}
			startServer(t, s)
			if err := s.Stop(t.Context()); err != nil {
				t.Fatalf("Stop: %v", err)
			}
		})
	}
}

func TestStartTwice(t *testing.T) {
	t.Parallel()

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, s)
	t.Cleanup(func() { _ = s.Stop(context.Background()) })

	if err := s.Start(t.Context()); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatalf("second Start = %v, want ErrAlreadyStarted", err)
	}
}

func TestStartAfterStop(t *testing.T) {
	t.Parallel()

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, s)
	if err := s.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(t.Context()); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatalf("Start after Stop = %v, want ErrAlreadyStarted", err)
	}
}

func TestHandleAfterStartPanics(t *testing.T) {
	t.Parallel()

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, s)
	t.Cleanup(func() { _ = s.Stop(context.Background()) })

	defer func() {
		if recover() == nil {
			t.Fatal("Handle after Start: want panic")
		}
	}()
	s.Handle("GET /late", http.NotFoundHandler())
}

func TestStopWithoutStart(t *testing.T) {
	t.Parallel()

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(t.Context()); err != nil {
		t.Fatalf("Stop without Start = %v, want nil", err)
	}
}

func TestStopWaitsActiveRequest(t *testing.T) {
	t.Parallel()

	entered := make(chan struct{})
	release := make(chan struct{})
	var finished atomic.Bool
	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("GET /slow", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		finished.Store(true)
		_, _ = io.WriteString(w, "done")
	}))
	base := startServer(t, s)

	type result struct {
		status int
		err    error
	}
	respc := make(chan result, 1)
	client := newClient(t, false)
	go func() {
		resp, err := get(context.Background(), client, base+"/slow")
		if err != nil {
			respc <- result{err: err}
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		respc <- result{status: resp.StatusCode}
	}()
	<-entered

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stopc := make(chan error, 1)
	go func() { stopc <- s.Stop(ctx) }()

	<-s.stopping // Stop начался
	select {
	case err := <-stopc:
		t.Fatalf("Stop returned %v before the active request finished", err)
	default:
	}
	close(release)

	if err := <-stopc; err != nil {
		t.Fatalf("Stop = %v, want nil", err)
	}
	if !finished.Load() {
		t.Fatal("Stop returned before the handler finished")
	}
	if r := <-respc; r.err != nil || r.status != http.StatusOK {
		t.Fatalf("response = %d, %v; want 200", r.status, r.err)
	}
}

var errListenerClose = errors.New("listener close failed")

// closeErrListener — настоящий TCP-слушатель, Close которого возвращает ошибку.
type closeErrListener struct{ net.Listener }

func (l closeErrListener) Close() error {
	_ = l.Listener.Close()
	return errListenerClose
}

// TestStopShutdownError: ошибка Shutdown, не связанная со сроком ctx, не ведёт
// к отмене запросов и Close: Stop дожидается обработчика и возвращает её.
func TestStopShutdownError(t *testing.T) {
	t.Parallel()

	entered := make(chan struct{})
	release := make(chan struct{})
	handlerCtxErr := make(chan error, 1)
	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.listen = func(ctx context.Context, network, addr string) (net.Listener, error) {
		ln, err := new(net.ListenConfig).Listen(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return closeErrListener{ln}, nil
	}
	s.Handle("GET /slow", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		handlerCtxErr <- r.Context().Err()
		_, _ = io.WriteString(w, "done")
	}))
	base := startServer(t, s)

	client := newClient(t, false)
	respc := make(chan error, 1)
	go func() {
		resp, err := get(context.Background(), client, base+"/slow")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		respc <- err
	}()
	<-entered

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stopc := make(chan error, 1)
	go func() { stopc <- s.Stop(ctx) }()
	<-s.stopping
	close(release)

	if err := <-stopc; !errors.Is(err, errListenerClose) {
		t.Fatalf("Stop = %v, want errListenerClose in chain", err)
	}
	if err := <-handlerCtxErr; err != nil {
		t.Errorf("handler context = %v, want not canceled", err)
	}
	if err := <-respc; err != nil {
		t.Errorf("client: %v", err)
	}
}

// TestStopCancelsThenCloses: обработчик игнорирует Shutdown — Stop отменяет
// BaseContext, затем закрывает соединения и возвращается не позже дедлайна.
func TestStopCancelsThenCloses(t *testing.T) {
	t.Parallel()

	entered := make(chan struct{})
	canceled := make(chan struct{})
	forever := make(chan struct{})
	t.Cleanup(func() { close(forever) })

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("GET /stuck", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-forever:
			return
		}
		<-forever // отмену видит, но не завершается
	}))
	base := startServer(t, s)

	respc := make(chan error, 1)
	client := newClient(t, false)
	go func() {
		resp, err := get(context.Background(), client, base+"/stuck")
		if err == nil {
			_ = resp.Body.Close()
		}
		respc <- err
	}()
	<-entered

	deadline := time.Now().Add(2 * time.Second)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	err = s.Stop(ctx)
	returned := time.Now()

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop = %v, want context.DeadlineExceeded in chain", err)
	}
	if late := returned.Sub(deadline); late > 100*time.Millisecond {
		t.Errorf("Stop returned %v after the deadline", late)
	}
	<-canceled // шаг 3 отменил контекст запроса; без отмены тест повиснет
	if err := <-respc; err == nil {
		t.Error("client: want error from closed connection, got response")
	}
}

// TestStopWithoutDeadline: без дедлайна Stop мягко ждёт до отмены ctx, затем
// сразу отменяет обработчики и закрывает соединения.
func TestStopWithoutDeadline(t *testing.T) {
	t.Parallel()

	entered := make(chan struct{})
	canceled := make(chan struct{})
	forever := make(chan struct{})
	t.Cleanup(func() { close(forever) })

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("GET /stuck", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-forever:
		}
	}))
	base := startServer(t, s)

	client := newClient(t, false)
	respc := make(chan struct{})
	go func() {
		defer close(respc)
		resp, err := get(context.Background(), client, base+"/stuck")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-entered

	ctx, cancel := context.WithCancel(t.Context())
	stopc := make(chan error, 1)
	go func() { stopc <- s.Stop(ctx) }()
	<-s.stopping
	select {
	case <-canceled:
		t.Fatal("handler canceled before ctx was done")
	default:
	}
	cancel()

	if err := <-stopc; !errors.Is(err, context.Canceled) {
		t.Fatalf("Stop = %v, want context.Canceled in chain", err)
	}
	// Stop не ждёт обработчики после отмены: отмену они видят позже.
	<-canceled
	<-respc
}

var errAccept = errors.New("accept failed")

// fakeListener отдаёт errAccept, когда закрыт fail, и net.ErrClosed после Close.
type fakeListener struct {
	fail      chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
}

func newFakeListener() *fakeListener {
	return &fakeListener{fail: make(chan struct{}), closed: make(chan struct{})}
}

func (l *fakeListener) Accept() (net.Conn, error) {
	select {
	case <-l.fail:
		return nil, errAccept
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *fakeListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *fakeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
}

func withFakeListener(s *Server, ln net.Listener) {
	s.listen = func(context.Context, string, string) (net.Listener, error) { return ln, nil }
}

func TestFailedOnServeError(t *testing.T) {
	t.Parallel()

	t.Run("before stop", func(t *testing.T) {
		t.Parallel()

		ln := newFakeListener()
		s, err := New(testConfig(), quiet)
		if err != nil {
			t.Fatal(err)
		}
		withFakeListener(s, ln)
		startServer(t, s)
		if ch := s.Failed(); s.Failed() != ch {
			t.Error("Failed returns different channels")
		}
		close(ln.fail)

		if err := <-s.Failed(); !errors.Is(err, errAccept) {
			t.Fatalf("Failed = %v, want errAccept in chain", err)
		}
		if err := s.Stop(t.Context()); err != nil {
			t.Fatalf("Stop after failure = %v, want nil", err)
		}
	})

	t.Run("after stop", func(t *testing.T) {
		t.Parallel()

		ln := newFakeListener()
		s, err := New(testConfig(), quiet)
		if err != nil {
			t.Fatal(err)
		}
		withFakeListener(s, ln)
		startServer(t, s)
		if err := s.Stop(t.Context()); err != nil {
			t.Fatalf("Stop = %v", err)
		}
		// Serve уже вышел; отказ, о котором узнали после Stop, не пишется.
		s.serveFailed(errAccept)
		select {
		case err := <-s.Failed():
			t.Fatalf("Failed after Stop = %v, want nothing", err)
		default:
		}
	})
}
