package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/encoding/protojson"

	examplev1 "github.com/a1exv1/go-platform-httpserver/examples/gen/example/v1"
	"github.com/a1exv1/go-platform-httpserver/examples/gen/example/v1/examplev1connect"
)

// waitTimeout — общий предел ожидания внешнего состояния в тесте.
const waitTimeout = 5 * time.Second

// headerClient добавляет заголовки к каждому запросу: так клиент Connect
// передаёт значение собственного пропагатора.
type headerClient struct {
	client *http.Client
	header http.Header
}

func (c headerClient) Do(r *http.Request) (*http.Response, error) {
	for k, v := range c.header {
		r.Header[k] = v
	}
	return c.client.Do(r)
}

// newClient — клиент с заданными протоколами и своим пулом соединений,
// простаивающие соединения закрываются в конце теста.
func newClient(t *testing.T, set func(*http.Protocols)) *http.Client {
	t.Helper()
	var p http.Protocols
	set(&p)
	c := &http.Client{Transport: &http.Transport{Protocols: &p}}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

// get выполняет GET и возвращает статус, заголовки и тело ответа.
func get(ctx context.Context, t *testing.T, c *http.Client, url string, header http.Header) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(body)
}

// pollUntil повторяет check с шагом 10ms, пока он не вернёт true, не дольше waitTimeout.
func pollUntil(t *testing.T, what string, check func() bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(waitTimeout)
	for !check() {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("за %s не дождались: %s", waitTimeout, what)
		}
	}
}

// TestFullCycle — условие выпуска: сервис на core и httpserver запускается,
// отвечает по Connect, gRPC, HTTP/1.1 JSON и REST, отдаёт файл, а при отмене
// ctx снимает готовность и дорабатывает активный запрос.
func TestFullCycle(t *testing.T) {
	t.Parallel()

	slowEntered := make(chan struct{})
	slowRelease := make(chan struct{})
	cfg := config{
		// Пауза drain — окно, в котором тест видит Connection: close от Drain.
		DrainDelay:      time.Second,
		ShutdownTimeout: waitTimeout,
		slow:            slowGate{entered: slowEntered, release: slowRelease},
	}
	cfg.HTTP.Addr = "127.0.0.1:0"
	cfg.Debug.Addr = "127.0.0.1:0"

	type addrs struct{ http, debug net.Addr }
	started := make(chan addrs, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runErr := make(chan error, 1)
	go func() {
		runErr <- run(ctx, cfg, slog.New(slog.DiscardHandler), func(httpAddr, debugAddr net.Addr) {
			started <- addrs{httpAddr, debugAddr}
		})
	}()

	var a addrs
	select {
	case a = <-started:
	case err := <-runErr:
		t.Fatalf("run вернулся до запуска: %v", err)
	case <-time.After(waitTimeout):
		t.Fatal("сервис не запустился")
	}
	base := "http://" + a.http.String()
	debugBase := "http://" + a.debug.String()
	tenant := http.Header{"X-Tenant": {"acme"}}
	reqCtx := t.Context()
	h1 := newClient(t, func(p *http.Protocols) { p.SetHTTP1(true) })
	h2c := newClient(t, func(p *http.Protocols) { p.SetUnencryptedHTTP2(true) }) // prior knowledge

	if status, _, _ := get(reqCtx, t, h1, debugBase+"/readyz", nil); status != http.StatusOK {
		t.Fatalf("/readyz после запуска: %d, ожидался 200", status)
	}

	t.Run("GetFile", func(t *testing.T) {
		tests := []struct {
			name string
			call func(t *testing.T) (*examplev1.GetFileResponse, error)
		}{
			{"connect json http1", func(*testing.T) (*examplev1.GetFileResponse, error) {
				req, err := http.NewRequestWithContext(reqCtx, http.MethodPost,
					base+examplev1connect.FilesServiceGetFileProcedure, strings.NewReader(`{"id":"42"}`))
				if err != nil {
					return nil, err
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Tenant", "acme")
				resp, err := h1.Do(req)
				if err != nil {
					return nil, err
				}
				defer func() { _ = resp.Body.Close() }()
				if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 1 {
					return nil, errors.New("ответ " + resp.Proto + " " + resp.Status + ", ожидался HTTP/1.1 200")
				}
				return decodeFile(resp.Body)
			}},
			{"connect client", func(*testing.T) (*examplev1.GetFileResponse, error) {
				return rpcClient(base, h1, tenant).GetFile(reqCtx, &examplev1.GetFileRequest{Id: "42"})
			}},
			{"grpc h2c", func(*testing.T) (*examplev1.GetFileResponse, error) {
				return rpcClient(base, h2c, tenant, connecthttp.WithGRPC()).GetFile(reqCtx, &examplev1.GetFileRequest{Id: "42"})
			}},
			{"rest vanguard", func(t *testing.T) (*examplev1.GetFileResponse, error) {
				status, header, body := get(reqCtx, t, h1, base+"/api/v1/files/42", tenant)
				if status != http.StatusOK {
					return nil, fmt.Errorf("REST: статус %d: %s", status, body)
				}
				if ct := header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
					return nil, errors.New("REST Content-Type: " + ct)
				}
				return decodeFile(strings.NewReader(body))
			}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				got, err := tt.call(t)
				if err != nil {
					t.Fatal(err)
				}
				if got.GetId() != "42" || got.GetName() != "file-42" {
					t.Errorf("ответ %v, ожидались id 42 и name file-42", got)
				}
				// Значение собственного пропагатора дошло до сгенерированного обработчика.
				if got.GetTenant() != "acme" {
					t.Errorf("tenant = %q, ожидался acme", got.GetTenant())
				}
			})
		}
	})

	t.Run("file", func(t *testing.T) {
		status, header, body := get(reqCtx, t, h1, base+"/files/report.csv", tenant)
		if status != http.StatusOK {
			t.Fatalf("статус %d, ожидался 200", status)
		}
		for k, want := range map[string]string{
			"Content-Disposition": `attachment; filename="report.csv"`,
			"Content-Type":        "text/csv",
			"X-Tenant":            "acme", // пропагатор виден и обычному обработчику
		} {
			if got := header.Get(k); got != want {
				t.Errorf("%s = %q, ожидался %q", k, got, want)
			}
		}
		if body != reportCSV {
			t.Errorf("тело %q, ожидалось %q", body, reportCSV)
		}

		if status, _, _ := get(reqCtx, t, h1, base+"/files/missing.csv", nil); status != http.StatusNotFound {
			t.Errorf("неизвестный файл: статус %d, ожидался 404", status)
		}
	})

	// Остановка: активный Slow висит, ctx Run отменён.
	slowDone := make(chan error, 1)
	var slowResp *examplev1.SlowResponse
	go func() {
		var err error
		slowResp, err = rpcClient(base, h2c, nil).Slow(reqCtx, &examplev1.SlowRequest{})
		slowDone <- err
	}()
	select {
	case <-slowEntered:
	case err := <-slowDone:
		t.Fatalf("Slow вернулся до сигнала: %v", err)
	case <-time.After(waitTimeout):
		t.Fatal("Slow не дошёл до обработчика")
	}

	cancel()

	// Готовность снята сразу (OnShutdown), debug-сервер работает до конца остановки.
	pollUntil(t, "/readyz 503", func() bool {
		status, _, _ := get(reqCtx, t, h1, debugBase+"/readyz", nil)
		return status == http.StatusServiceUnavailable
	})
	// Drain: публичный сервер ещё отвечает (пауза drain), но HTTP/1.1-ответы несут
	// Connection: close, и клиент не переиспользует соединение.
	drainReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/files/report.csv", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	drainResp, err := h1.Do(drainReq)
	if err != nil {
		t.Fatalf("запрос во время drain: %v", err)
	}
	_, _ = io.Copy(io.Discard, drainResp.Body)
	_ = drainResp.Body.Close()
	if drainResp.StatusCode != http.StatusOK || !drainResp.Close {
		t.Fatalf("во время drain: статус %d, Close %v; ожидались 200 и Connection: close",
			drainResp.StatusCode, drainResp.Close)
	}

	// После паузы drain Stop закрывает слушатель публичного сервера, а Slow ещё активен.
	pollUntil(t, "слушатель публичного сервера закрыт", func() bool {
		conn, err := (&net.Dialer{}).DialContext(reqCtx, "tcp", a.http.String())
		if err != nil {
			return true
		}
		_ = conn.Close()
		return false
	})
	select {
	case err := <-runErr:
		t.Fatalf("run вернулся при активном запросе: %v", err)
	default:
	}

	close(slowRelease)
	select {
	case err := <-slowDone:
		if err != nil {
			t.Fatalf("Slow оборван при остановке: %v", err)
		}
		if slowResp.GetStatus() != "done" {
			t.Errorf("Slow status = %q, ожидался done", slowResp.GetStatus())
		}
	case <-time.After(waitTimeout):
		t.Fatal("Slow не получил ответ")
	}
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(waitTimeout):
		t.Fatal("run не вернулся после остановки")
	}
}

func rpcClient(base string, c *http.Client, header http.Header, opts ...connecthttp.Option) examplev1connect.FilesServiceClient {
	tr := connecthttp.NewTransport(headerClient{client: c, header: header}, base, opts...)
	return examplev1connect.NewFilesServiceClient(connect.NewClient(tr))
}

// decodeFile разбирает ответ GetFile в JSON.
func decodeFile(r io.Reader) (*examplev1.GetFileResponse, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var v examplev1.GetFileResponse
	if err := protojson.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	return &v, nil
}
