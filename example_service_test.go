package httpserver_test

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/a1exv1/go-platform-core/buildinfo"
	"github.com/a1exv1/go-platform-core/config"
	"github.com/a1exv1/go-platform-core/health"
	"github.com/a1exv1/go-platform-core/lifecycle"
	"github.com/a1exv1/go-platform-core/logx"

	httpserver "github.com/a1exv1/go-platform-httpserver"
)

// serviceConfig — корневой конфиг сервиса. Префикс переменных httpserver
// задаёт сервис: HTTP_ADDR, HTTP_WRITE_TIMEOUT, DEBUG_ADDR и т. д.
type serviceConfig struct {
	Service buildinfo.Config
	Log     logx.Config
	HTTP    httpserver.Config `envPrefix:"HTTP_"`
	Debug   httpserver.Config `envPrefix:"DEBUG_"`
}

// runService повторяет run() из main сервиса. В main ctx даёт
// lifecycle.NotifyContext, телеметрию подключает go-platform-otelx.
func runService(ctx context.Context, env map[string]string) error {
	cfg, err := config.Load[serviceConfig](config.WithEnvironment(env))
	if err != nil {
		return err
	}
	info := buildinfo.New(cfg.Service)
	log := logx.New(cfg.Log, info, logx.WithWriter(io.Discard))

	hl := health.New(health.WithLogger(log))
	// metrics — tel.MetricsHandler() из go-platform-otelx; nil — без /metrics.
	dbg, err := httpserver.NewDebug(cfg.Debug, hl, nil, httpserver.WithLogger(log))
	if err != nil {
		return err
	}
	srv, err := httpserver.New(cfg.HTTP, httpserver.WithLogger(log))
	if err != nil {
		return err
	}
	srv.Handle("GET /hello", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello")
	}))

	ctx, stop := context.WithCancel(ctx) // вместо сигнала
	defer stop()

	app := lifecycle.New(
		lifecycle.WithLogger(log),
		lifecycle.WithDrainDelay(0), // в сервисе — значение по умолчанию 10s
		lifecycle.OnStarted(hl.MarkStarted),
		lifecycle.OnStarted(func() {
			go func() { // хуки возвращаются сразу
				defer stop()
				fmt.Println("GET /hello:", status(ctx, srv, "/hello"))
				fmt.Println("GET /readyz:", status(ctx, dbg, "/readyz"))
			}()
		}),
		lifecycle.OnShutdown(hl.MarkShuttingDown), // /readyz 503
		lifecycle.OnShutdown(srv.Drain),           // Connection: close и GOAWAY
	)
	// Debug-сервер — первым: останавливается последним, пробы отвечают до конца.
	app.Add("debug", dbg)
	app.Add("http", srv)
	return app.Run(ctx)
}

// status выполняет GET к запущенному серверу и возвращает статус ответа.
func status(ctx context.Context, s *httpserver.Server, path string) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.Addr().String()+path, http.NoBody)
	if err != nil {
		return 0
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func Example_service() {
	err := runService(context.Background(), map[string]string{
		"SERVICE_NAME": "demo",
		"HTTP_ADDR":    "127.0.0.1:0", // в сервисе — умолчание :8080
		"DEBUG_ADDR":   "127.0.0.1:0", // в сервисе — умолчание :8081
	})
	fmt.Println("run:", err)
	// Output:
	// GET /hello: 200
	// GET /readyz: 200
	// run: <nil>
}
