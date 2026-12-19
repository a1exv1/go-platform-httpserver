package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// maxGrace — верхняя граница шага мягкой остановки в Stop.
const maxGrace = time.Second

// Server — HTTP-сервер с жизненным циклом lifecycle.Component и
// lifecycle.Failer. Одноразовый: после Stop повторный Start не поддерживается.
// Методы безопасны для одновременного вызова.
type Server struct {
	cfg  Config
	opts options
	mux  *http.ServeMux

	// debug — сервер создан NewDebug: цепочка только из recover, Drain не действует.
	debug bool

	handlerOnce sync.Once
	handlerVal  http.Handler

	// chainHook — тестовый хук: вызывается при входе запроса в каждое звено
	// цепочки; в рабочем коде nil.
	chainHook func(name string)

	// listen открывает слушающий сокет; тесты пакета подменяют его.
	listen func(ctx context.Context, network, addr string) (net.Listener, error)

	// baseCtx — родитель контекстов запросов; cancelBase отменяет его в Stop.
	baseCtx    context.Context //nolint:containedctx // BaseContext http.Server живёт дольше Start
	cancelBase context.CancelFunc

	// draining — был Drain: звено state ставит в ответы Connection: close.
	draining atomic.Bool

	stopping  chan struct{} // закрывается в начале Stop
	serveDone chan struct{} // закрывается, когда горутина Serve вышла
	failed    chan error    // ёмкость 1, не закрывается

	mu      sync.Mutex
	started bool
	stopped bool
	srv     *http.Server
	addr    net.Addr
}

// New создаёт публичный сервер. Сетевого I/O нет: порт открывает Start.
// Ошибка — только от Config.Validate.
func New(cfg Config, opts ...Option) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	o := defaultOptions()
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return newServer(cfg.withDefaults(defaultAddr), o), nil
}

func newServer(cfg Config, o options) *Server {
	baseCtx, cancel := context.WithCancel(context.Background())
	s := &Server{
		cfg:        cfg,
		opts:       o,
		mux:        http.NewServeMux(),
		listen:     new(net.ListenConfig).Listen,
		baseCtx:    baseCtx,
		cancelBase: cancel,
		stopping:   make(chan struct{}),
		serveDone:  make(chan struct{}),
		failed:     make(chan error, 1),
	}
	return s
}

// Handle регистрирует обработчик на внутреннем http.ServeMux (шаблоны
// Go 1.22+). Сигнатура совпадает с connecthttp.ServeMux. После Start —
// паника: маршруты задаются до запуска.
func (s *Server) Handle(pattern string, h http.Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		panic("httpserver: Handle called after Start")
	}
	s.mux.Handle(pattern, h)
}

// buildChain собирает цепочку в порядке спецификации, снаружи внутрь: state,
// telemetry, request-id, access-log, recover, cors (если включён), затем
// WithMiddleware, последним mux. У debug-сервера — только recover и mux.
func (s *Server) buildChain() http.Handler {
	if s.debug {
		return s.buildDebugChain()
	}
	links := []namedLink{
		{"state", s.state},
		{"telemetry", s.telemetry},
		{"request-id", s.requestID},
		{"access-log", s.accessLog},
		{"recover", s.recoverer},
		{"cors", s.cors},
	}
	for _, m := range s.opts.middleware {
		links = append(links, namedLink{"user", m})
	}
	var h http.Handler = s.mux
	for i := len(links) - 1; i >= 0; i-- {
		link := links[i].wrap
		if s.chainHook != nil {
			link = hookLink(links[i].name, link, s.chainHook)
		}
		h = link(h)
	}
	return h
}

// buildDebugChain — цепочка debug-сервера: только recover, затем mux.
func (s *Server) buildDebugChain() http.Handler {
	link := s.recoverer
	if s.chainHook != nil {
		link = hookLink("recover", link, s.chainHook)
	}
	return link(s.mux)
}

// namedLink — звено цепочки с именем для тестового хука порядка.
type namedLink struct {
	name string
	wrap func(http.Handler) http.Handler
}

// hookLink оборачивает звено: перед ним на каждом запросе вызывается hook(name).
func hookLink(name string, link func(http.Handler) http.Handler, hook func(string)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		inner := link(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hook(name)
			inner.ServeHTTP(w, r)
		})
	}
}

// Handler возвращает всю цепочку обработки вместе с mux: для httptest.
// Цепочка собирается один раз, при первом вызове Handler или Start.
func (s *Server) Handler() http.Handler {
	s.handlerOnce.Do(func() {
		s.handlerVal = s.buildChain()
	})
	return s.handlerVal
}

// Start открывает порт Config.Addr и запускает Serve в горутине. Ошибка
// порта — ошибка Start, после неё Start можно вызвать снова. Если ctx уже
// отменён или истёк, Start порт не открывает и возвращает ошибку с ctx.Err()
// в цепочке (контракт lifecycle.Component); Start можно вызвать снова. Повторный Start
// после успешного — ErrAlreadyStarted. ctx нужен только на время открытия
// порта: запросы получают контекст сервера, его отменяет Stop.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return ErrAlreadyStarted
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("httpserver: start: %w", err)
	}

	ln, err := s.listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("httpserver: listen %s: %w", s.cfg.Addr, err)
	}
	s.started = true
	s.addr = ln.Addr()
	s.srv = s.newHTTPServer()
	go s.serve(s.srv, ln)
	return nil
}

// newHTTPServer собирает http.Server из конфига: HTTP/1.1 и h2c на одном
// порту. Отрицательные ReadTimeout и WriteTimeout становятся 0: для net/http
// это «без таймаута». IdleTimeout передаётся как есть: 0 net/http заменил бы
// на ReadTimeout, а отрицательное значение и в HTTP/1, и в HTTP/2 означает
// «без таймаута простоя».
func (s *Server) newHTTPServer() *http.Server {
	var p http.Protocols
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	return &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           s.Handler(),
		Protocols:         &p,
		ReadHeaderTimeout: nonNegative(s.cfg.ReadHeaderTimeout),
		ReadTimeout:       nonNegative(s.cfg.ReadTimeout),
		WriteTimeout:      nonNegative(s.cfg.WriteTimeout),
		IdleTimeout:       s.cfg.IdleTimeout, // после withDefaults не 0
		MaxHeaderBytes:    s.cfg.MaxHeaderBytes,
		BaseContext:       func(net.Listener) context.Context { return s.baseCtx },
		ErrorLog:          slog.NewLogLogger(s.opts.logger.Handler(), slog.LevelWarn),
	}
}

func nonNegative(d time.Duration) time.Duration {
	return max(d, 0)
}

func (s *Server) serve(srv *http.Server, ln net.Listener) {
	defer close(s.serveDone)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		s.serveFailed(err)
	}
}

// serveFailed сообщает отказ Serve в Failed, если Stop ещё не вызван.
// Отправка одна и неблокирующая (контракт lifecycle.Failer).
func (s *Server) serveFailed(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	select {
	case s.failed <- fmt.Errorf("httpserver: serve: %w", err):
	default:
	}
}

// Failed возвращает канал отказа Serve (контракт lifecycle.Failer): ёмкость 1,
// не больше одной отправки, канал не закрывается, после Stop в него не пишут.
func (s *Server) Failed() <-chan error {
	return s.failed
}

// Addr возвращает адрес, который слушает сервер, после Start; до Start — nil.
// Нужен тестам с портом ":0".
func (s *Server) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// Stop останавливает сервер и возвращается не позже дедлайна ctx. Пусть D —
// дедлайн, g = min(1s, (D − сейчас)/2):
//  1. закрывает канал Stopping;
//  2. Shutdown до D − g — мягкая остановка: новые соединения не принимаются,
//     активные запросы дорабатывают;
//  3. не успел — отменяет контекст запросов и даёт Shutdown время до D − g/2;
//  4. не успел — Close и ожидание выхода Serve до D; ошибка содержит
//     context.DeadlineExceeded.
//
// Без дедлайна в ctx шаг 2 длится до отмены ctx, шаги 3–4 идут без ожидания,
// а ошибка содержит ctx.Err(). Другая ошибка Shutdown (закрытие слушателя)
// не ведёт к шагам 3–4: Stop дожидается Serve и возвращает её.
//
// Stop без Start возвращает nil. Повторный или одновременный Stop сразу
// возвращает nil и не ждёт завершения первого.
func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.started || s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	close(s.stopping)
	srv := s.srv
	s.mu.Unlock()
	defer s.cancelBase()

	deadline, hasDeadline := ctx.Deadline()
	soft, hard := ctx, ctx
	if hasDeadline {
		g := max(0, min(maxGrace, time.Until(deadline)/2))
		var cancelSoft, cancelHard context.CancelFunc
		soft, cancelSoft = context.WithDeadline(ctx, deadline.Add(-g))
		defer cancelSoft()
		hard, cancelHard = context.WithDeadline(ctx, deadline.Add(-g/2))
		defer cancelHard()
	}

	if err := srv.Shutdown(soft); !isContextErr(err) {
		return s.finishStop(ctx, err)
	}
	s.cancelBase()
	if err := srv.Shutdown(hard); !isContextErr(err) {
		return s.finishStop(ctx, err)
	}
	_ = srv.Close() // ошибка закрытия слушателя уже не важна: Stop и так неуспешен
	s.waitServe(ctx)

	cause := ctx.Err()
	if cause == nil {
		cause = context.DeadlineExceeded
	}
	return fmt.Errorf("httpserver: stop: forced close: %w", cause)
}

// isContextErr — Shutdown не успел к сроку ctx. Другие ошибки (закрытие
// слушателя) означают, что соединения уже закрыты: эскалация не нужна.
func isContextErr(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// finishStop завершает Stop после Shutdown, который не упёрся в срок: ждёт
// выхода Serve (не дольше ctx) и возвращает ошибку Shutdown, если она есть.
func (s *Server) finishStop(ctx context.Context, err error) error {
	s.waitServe(ctx)
	if err != nil {
		return fmt.Errorf("httpserver: stop: %w", err)
	}
	return nil
}

// waitServe ждёт выхода горутины Serve, но не дольше ctx. После успешного
// Shutdown Serve уже вернулся, ожидание мгновенное.
func (s *Server) waitServe(ctx context.Context) {
	select {
	case <-s.serveDone:
	case <-ctx.Done():
	}
}
