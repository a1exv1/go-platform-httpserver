// Command service — пример сервиса на go-platform-core и go-platform-httpserver:
// унарные процедуры Connect (Connect, gRPC, gRPC-Web) через connecthttp.Mount
// без адаптера, REST по правилам google.api.http через vanguard на /api/,
// отдача файла потоком и debug-сервер с пробами.
//
// Тест полного цикла в main_test.go — условие выпуска httpserver.
package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/vanguard"
	"go.opentelemetry.io/otel/propagation"

	"github.com/a1exv1/go-platform-core/health"
	"github.com/a1exv1/go-platform-core/lifecycle"

	httpserver "github.com/a1exv1/go-platform-httpserver"
	examplev1 "github.com/a1exv1/go-platform-httpserver/examples/gen/example/v1"
	"github.com/a1exv1/go-platform-httpserver/examples/gen/example/v1/examplev1connect"
)

// config — конфигурация сервиса. В настоящем сервисе её читают из окружения
// (теги env у httpserver.Config, префиксы HTTP_ и DEBUG_).
type config struct {
	HTTP  httpserver.Config
	Debug httpserver.Config
	// DrainDelay и ShutdownTimeout: нуль и отрицательные — значения lifecycle.ServicePreset
	// (отрицательные lifecycle не принимает).
	DrainDelay      time.Duration
	ShutdownTimeout time.Duration

	slow slowGate // только для теста
}

// slowGate управляет процедурой Slow из теста: entered получает сигнал, когда
// запрос дошёл до обработчика, release отпускает его. Нулевое значение — Slow
// отвечает сразу.
type slowGate struct {
	entered chan<- struct{}
	release <-chan struct{}
}

func main() {
	os.Exit(mainCode())
}

func mainCode() int {
	ctx, stop := lifecycle.NotifyContext(context.Background())
	defer stop()
	if err := run(ctx, config{}, slog.Default(), nil); err != nil {
		slog.ErrorContext(ctx, "service stopped with error", slog.Any("err", err))
		return 1
	}
	return 0
}

// run собирает сервис и работает до отмены ctx. log — логгер всех компонентов.
// onStarted (может быть nil) получает адреса публичного и debug-сервера после
// запуска всех компонентов.
func run(ctx context.Context, cfg config, log *slog.Logger, onStarted func(httpAddr, debugAddr net.Addr)) error {
	prop := propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{}, tenantPropagator{})

	hl := health.New(health.WithLogger(log))
	dbg, err := httpserver.NewDebug(cfg.Debug, hl, nil, httpserver.WithLogger(log))
	if err != nil {
		return fmt.Errorf("debug server: %w", err)
	}
	srv, err := httpserver.New(cfg.HTTP, httpserver.WithLogger(log), httpserver.WithPropagator(prop))
	if err != nil {
		return fmt.Errorf("http server: %w", err)
	}

	cs := connect.NewServer()
	examplev1connect.RegisterFilesServiceHandler(cs, &filesService{slow: cfg.slow})
	// Connect, gRPC, gRPC-Web: шаблон на каждую процедуру.
	connecthttp.Mount(srv, cs)
	// REST: vanguard ставит catch-all "/", поэтому — на под-mux под /api/.
	// Правила google.api.http описывают пути без /api, префикс снимает StripPrefix.
	rest := http.NewServeMux()
	if err := vanguard.Mount(rest, cs); err != nil {
		return fmt.Errorf("vanguard: %w", err)
	}
	srv.Handle("/api/", http.StripPrefix("/api", rest))
	// Отдача файла: дольше WriteTimeout, поэтому LongLived.
	srv.Handle("GET /files/{name}", httpserver.LongLived(fileHandler(log)))

	opts := []lifecycle.Option{
		lifecycle.ServicePreset(),
		lifecycle.WithLogger(log),
		lifecycle.OnStarted(hl.MarkStarted),
		lifecycle.OnShutdown(hl.MarkShuttingDown),
		lifecycle.OnShutdown(srv.Drain),
	}
	if cfg.DrainDelay > 0 {
		opts = append(opts, lifecycle.WithDrainDelay(cfg.DrainDelay))
	}
	if cfg.ShutdownTimeout > 0 {
		opts = append(opts, lifecycle.WithShutdownTimeout(cfg.ShutdownTimeout))
	}
	if onStarted != nil {
		opts = append(opts, lifecycle.OnStarted(func() { onStarted(srv.Addr(), dbg.Addr()) }))
	}
	app := lifecycle.New(opts...)
	// Debug-сервер — первым: останавливается последним, пробы отвечают до конца остановки.
	app.Add("debug", dbg)
	app.Add("http", srv)
	if err := app.Run(ctx); err != nil {
		return fmt.Errorf("app: %w", err)
	}
	return nil
}

// filesService реализует сгенерированный examplev1connect.FilesServiceHandler.
type filesService struct {
	slow slowGate
}

func (*filesService) GetFile(ctx context.Context, req *examplev1.GetFileRequest) (*examplev1.GetFileResponse, error) {
	if req.GetId() == "" {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "id is required")
	}
	return &examplev1.GetFileResponse{
		Id:     req.GetId(),
		Name:   "file-" + req.GetId(),
		Tenant: tenantFromContext(ctx),
	}, nil
}

func (s *filesService) Slow(ctx context.Context, _ *examplev1.SlowRequest) (*examplev1.SlowResponse, error) {
	if s.slow.entered != nil {
		select {
		case s.slow.entered <- struct{}{}:
		case <-ctx.Done():
			return nil, fmt.Errorf("slow: %w", ctx.Err())
		}
	}
	if s.slow.release != nil {
		select {
		case <-s.slow.release:
		case <-ctx.Done():
			return nil, fmt.Errorf("slow: %w", ctx.Err())
		}
	}
	return &examplev1.SlowResponse{Status: "done"}, nil
}

// reportCSV — содержимое файла report.csv.
const reportCSV = "id,name\n1,alpha\n2,beta\n"

// fileHandler отдаёт файл потоком: строки пишутся прямо в ответ, без буфера
// со всем файлом в памяти.
func fileHandler(log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("name") != "report.csv" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", `attachment; filename="report.csv"`)
		if t := tenantFromContext(r.Context()); t != "" {
			w.Header().Set("X-Tenant", t)
		}
		cw := csv.NewWriter(w)
		for _, row := range [][]string{{"id", "name"}, {"1", "alpha"}, {"2", "beta"}} {
			if err := cw.Write(row); err != nil {
				break // ошибка записи в ответ; её же вернёт cw.Error ниже
			}
		}
		cw.Flush()
		// Заголовки уже отправлены: статус не поменять, остаётся записать в лог.
		if err := cw.Error(); err != nil {
			log.WarnContext(r.Context(), "file stream interrupted", slog.Any("err", err))
		}
	}
}

// tenantKey — ключ значения tenantPropagator в ctx.
type tenantKey struct{}

// tenantPropagator — собственный пропагатор сервиса: заголовок X-Tenant ↔
// значение в ctx. Ядро вызывает Extract для каждого входящего запроса.
type tenantPropagator struct{}

const tenantHeader = "X-Tenant"

func (tenantPropagator) Inject(ctx context.Context, c propagation.TextMapCarrier) {
	if t := tenantFromContext(ctx); t != "" {
		c.Set(tenantHeader, t)
	}
}

func (tenantPropagator) Extract(ctx context.Context, c propagation.TextMapCarrier) context.Context {
	if t := c.Get(tenantHeader); t != "" {
		return context.WithValue(ctx, tenantKey{}, t)
	}
	return ctx
}

func (tenantPropagator) Fields() []string { return []string{tenantHeader} }

func tenantFromContext(ctx context.Context) string {
	t, _ := ctx.Value(tenantKey{}).(string)
	return t
}
