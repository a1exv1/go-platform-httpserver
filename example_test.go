package httpserver_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/a1exv1/go-platform-core/health"

	httpserver "github.com/a1exv1/go-platform-httpserver"
)

// Публичный сервер: маршрут, запуск на свободном порту, запрос, остановка.
func Example() {
	log := slog.New(slog.DiscardHandler) // в сервисе — логгер logx
	srv, err := httpserver.New(httpserver.Config{Addr: "127.0.0.1:0"}, httpserver.WithLogger(log))
	if err != nil {
		fmt.Println(err)
		return
	}
	srv.Handle("GET /hello/{name}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "hello, %s", r.PathValue("name"))
	}))

	ctx := context.Background()
	if err := srv.Start(ctx); err != nil {
		fmt.Println(err)
		return
	}
	defer func() {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		fmt.Println("stop:", srv.Stop(sctx))
	}()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+srv.Addr().String()+"/hello/gopher", http.NoBody)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	fmt.Println(resp.StatusCode, string(body))
	fmt.Println("request id set:", resp.Header.Get("X-Request-Id") != "")
	// Output:
	// 200 hello, gopher
	// request id set: true
	// stop: <nil>
}

// Debug-сервер: пробы из health, /metrics и pprof. Его порт не публикуется
// наружу.
func ExampleNewDebug() {
	hl := health.New(health.WithLogger(slog.New(slog.DiscardHandler)))
	metrics := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "# metrics\n") // в сервисе — tel.MetricsHandler() из go-platform-otelx
	})
	dbg, err := httpserver.NewDebug(httpserver.Config{}, hl, metrics)
	if err != nil {
		fmt.Println(err)
		return
	}

	probe := func(path string) int {
		rec := httptest.NewRecorder()
		dbg.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))
		return rec.Code
	}
	fmt.Println("readyz before start:", probe("/readyz"))
	hl.MarkStarted() // lifecycle.OnStarted(hl.MarkStarted)
	fmt.Println("readyz started:", probe("/readyz"))
	hl.MarkShuttingDown() // lifecycle.OnShutdown(hl.MarkShuttingDown)
	fmt.Println("readyz shutting down:", probe("/readyz"))
	fmt.Println("livez:", probe("/livez"))
	fmt.Println("metrics:", probe("/metrics"))
	// Output:
	// readyz before start: 503
	// readyz started: 200
	// readyz shutting down: 503
	// livez: 200
	// metrics: 200
}

// Отдача файла дольше WriteTimeout: LongLived снимает дедлайны сервера с
// обработчика. Остановку обработчик замечает сам — по ctx запроса и Stopping.
func ExampleLongLived() {
	log := slog.New(slog.DiscardHandler)
	srv, err := httpserver.New(httpserver.Config{}, httpserver.WithLogger(log))
	if err != nil {
		fmt.Println(err)
		return
	}
	srv.Handle("GET /files/{name}", httpserver.LongLived(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", `attachment; filename="report.csv"`)
		for i := range 3 {
			select {
			case <-r.Context().Done():
				return // клиент ушёл или сервер отменил запросы
			case <-httpserver.Stopping(r.Context()):
				return // сервер начал Stop: дописывать не успеем
			default:
			}
			// Пишем частями прямо в ответ, без буфера всего файла в памяти.
			_, _ = fmt.Fprintf(w, "%d,row-%d\n", i, i)
		}
	})))

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/files/report.csv", http.NoBody))
	fmt.Print(rec.Code, " ", rec.Body.String())
	// Output:
	// 200 0,row-0
	// 1,row-1
	// 2,row-2
}

// errNotFound — ошибка предметной области обработчика.
var errNotFound = errors.New("order not found")

// SetOutcome сообщает ядру итог запроса, которого не видно по HTTP-статусу, и
// причину для access-log. Причина клиенту не уходит. Так же адаптер RPC
// сообщает код gRPC-ответа со статусом 200.
func ExampleSetOutcome() {
	// Обычный текстовый вывод без времени: в сервисе — JSON от logx.
	log := slog.New(slog.NewTextHandler(exampleStdout{}, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			switch a.Key {
			case slog.TimeKey, "duration", "remote_addr", "user_agent", "request_id", "trace_id":
				return slog.Attr{}
			}
			return a
		},
	}))
	srv, err := httpserver.New(httpserver.Config{}, httpserver.WithLogger(log))
	if err != nil {
		fmt.Println(err)
		return
	}
	srv.Handle("GET /orders/{id}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpserver.SetOutcome(r.Context(), httpserver.Outcome{
			Status: http.StatusNotFound,
			Code:   "not_found", // error.type в спане и метрике
			Err:    fmt.Errorf("order %s: %w", r.PathValue("id"), errNotFound),
		})
		http.Error(w, "not found", http.StatusNotFound) // клиенту — без причины
	}))

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders/42?token=secret", http.NoBody))
	fmt.Print("response: ", rec.Code, " ", rec.Body.String())
	// Output:
	// level=WARN msg="http request" method=GET path=/orders/42 route=/orders/{id} status=404 code=not_found request_size=0 response_size=10 err="order 42: order not found"
	// response: 404 not found
}

// exampleStdout пишет в os.Stdout в момент записи: вывод примера проверяет
// go test, а он подменяет os.Stdout.
type exampleStdout struct{}

func (exampleStdout) Write(p []byte) (int, error) {
	fmt.Print(string(p))
	return len(p), nil
}
