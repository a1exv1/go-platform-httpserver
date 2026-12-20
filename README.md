# go-platform-httpserver

Серверная библиотека платформы `go-platform`: публичный HTTP-сервер (HTTP/1.1 и h2c на одном порту), debug-сервер с пробами, `/metrics` и pprof, общая цепочка middleware и остановка без обрыва запросов в Kubernetes.

Модуль нейтрален к транспорту RPC: он принимает `http.Handler`. На одном порту работают Connect, gRPC и gRPC-Web, обычные обработчики (файлы, вебхуки, редиректы OAuth) и REST-транскодер. Адаптер connect-go (перехватчики, перевод ошибок, health RPC) — отдельный модуль `go-platform-connect`. Зависит от ядра [go-platform-core](https://github.com/a1exv1/go-platform-core) (`lifecycle`, `health`, `logx`) и OTel API; OTel SDK, Prometheus-клиента, `contrib`, Connect и protobuf в графе нет.

| Пакет | Назначение |
|---|---|
| `httpserver` | `New`, `NewDebug`, `Server` (`Handle`, `Start`, `Stop`, `Drain`, `Failed`, `Addr`, `Handler`), `Config`, опции `With*`; API для адаптеров RPC: `LongLived`, `Stopping`, `SetOutcome`, `Outcome`, `RequestID` |

## Установка

```sh
go get github.com/a1exv1/go-platform-httpserver@latest
```

Требуется Go 1.26 или новее.

## Пример

Публичный сервер и debug-сервер — компоненты `lifecycle.App`:

```go
type Config struct {
	Service buildinfo.Config
	Log     logx.Config
	OTel    otelx.Config      // OTEL_* без префикса
	HTTP    httpserver.Config `envPrefix:"HTTP_"`
	Debug   httpserver.Config `envPrefix:"DEBUG_"`
}

func run(ctx context.Context) (err error) {
	cfg, err := config.Load[Config]()
	if err != nil {
		return err
	}
	info := buildinfo.New(cfg.Service)
	log := logx.New(cfg.Log, info)
	logx.SetDefault(log)

	tel, err := otelx.Setup(ctx, cfg.OTel, info, otelx.WithLogger(log))
	if err != nil {
		return err
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = errors.Join(err, tel.Shutdown(sctx))
	}()

	hl := health.New(health.WithLogger(log))
	dbg, err := httpserver.NewDebug(cfg.Debug, hl, tel.MetricsHandler(), httpserver.WithLogger(log))
	if err != nil {
		return err
	}
	srv, err := httpserver.New(cfg.HTTP, httpserver.WithLogger(log))
	if err != nil {
		return err
	}
	srv.Handle("GET /files/{id}", httpserver.LongLived(files)) // files — ваш http.Handler

	app := lifecycle.New(
		lifecycle.WithLogger(log),
		lifecycle.OnStarted(hl.MarkStarted),
		lifecycle.OnShutdown(hl.MarkShuttingDown), // /readyz 503
		lifecycle.OnShutdown(srv.Drain),           // Connection: close и GOAWAY
	)
	app.Add("debug", dbg) // первым: останавливается последним, пробы отвечают до конца
	app.Add("http", srv)
	return app.Run(ctx)
}
```

`main` с `lifecycle.NotifyContext` — в README [go-platform-core](https://github.com/a1exv1/go-platform-core). Компилируемые версии: `Example_service` в [example_service_test.go](example_service_test.go), `Example`, `ExampleNewDebug`, `ExampleLongLived`, `ExampleSetOutcome` в [example_test.go](example_test.go). Полный сервис с Connect, gRPC, REST и отдачей файла — в модуле [examples/](examples/service/main.go), его тест полного цикла — условие выпуска.

## Переменные окружения

Имена в теге `env` у `httpserver.Config` — без префикса. Префикс задаёт сервис через `envPrefix`; по соглашению — `HTTP_` для публичного сервера и `DEBUG_` для debug-сервера, как в примере выше. Нулевое значение поля — умолчание, его подставляет `New`/`NewDebug` ([ADR 0016 go-platform-core](https://github.com/a1exv1/go-platform-core/blob/main/docs/adr/0016-config-defaults-in-code.md)); отрицательная длительность выключает таймаут. Значения длительностей — в формате Go (`30s`, `5m`, `-1s`), списков — через запятую.

| Публичный сервер | Debug-сервер | Поле `Config` | По умолчанию | Проверка `Validate` |
|---|---|---|---|---|
| `HTTP_ADDR` | `DEBUG_ADDR` | `Addr` | `:8080` / `:8081` | — (ошибку адреса даёт `Start`) |
| `HTTP_READ_HEADER_TIMEOUT` | `DEBUG_READ_HEADER_TIMEOUT` | `ReadHeaderTimeout` | `5s` | < 0 — ошибка: выключить нельзя (slowloris) |
| `HTTP_READ_TIMEOUT` | `DEBUG_READ_TIMEOUT` | `ReadTimeout` | `30s` | < 0 — выключен |
| `HTTP_WRITE_TIMEOUT` | `DEBUG_WRITE_TIMEOUT` | `WriteTimeout` | `60s` | < 0 — выключен |
| `HTTP_IDLE_TIMEOUT` | `DEBUG_IDLE_TIMEOUT` | `IdleTimeout` | `120s` | < 0 — выключен: простаивающие соединения HTTP/1 и HTTP/2 не закрываются по таймауту (не `ReadTimeout`, как у `net/http` при нуле) |
| `HTTP_MAX_HEADER_BYTES` | `DEBUG_MAX_HEADER_BYTES` | `MaxHeaderBytes` | 1 MiB | < 0 — ошибка |
| `HTTP_IGNORE_REMOTE_CONTEXT` | — | `IgnoreRemoteContext` | `false` | — |
| `HTTP_CORS_ALLOWED_ORIGINS` | — | `CORS.AllowedOrigins` | пусто — CORS выключен | `scheme://host[:port]` или `*`; `*` вместе с `ALLOW_CREDENTIALS` — ошибка |
| `HTTP_CORS_ALLOWED_METHODS` | — | `CORS.AllowedMethods` | пусто (GET, HEAD, POST разрешены всегда) | токен HTTP |
| `HTTP_CORS_ALLOWED_HEADERS` | — | `CORS.AllowedHeaders` | пусто | токен HTTP |
| `HTTP_CORS_EXPOSED_HEADERS` | — | `CORS.ExposedHeaders` | пусто | токен HTTP |
| `HTTP_CORS_ALLOW_CREDENTIALS` | — | `CORS.AllowCredentials` | `false` | — |

Debug-сервер читает тот же тип `Config`, но `IgnoreRemoteContext` и `CORS` у него не действуют. Ошибки `Validate` называют поле Go (`httpserver: ReadHeaderTimeout must not be negative`), а не переменную.

**`WRITE_TIMEOUT`** (60s) обрывает ответ, который пишется дольше минуты: отдачу большого файла, долгий отчёт, стрим. В HTTP/2 таймаут действует на поток. Либо поднимите `HTTP_WRITE_TIMEOUT` (или выключите: `-1s`), либо оберните долгий обработчик в `httpserver.LongLived` — это точнее: остальные обработчики сохраняют защиту.

## Опции

| Опция | Что делает | Debug-сервер |
|---|---|---|
| `WithLogger(l)` | access-log, стеки паник (Error), `ErrorLog` `net/http` (Warn); nil — `slog.Default()`. `request_id` и `trace_id` — только у логгера `logx`, см. ниже | действует |
| `WithTracerProvider(tp)`, `WithMeterProvider(mp)`, `WithPropagator(p)` | провайдеры OTel и пропагатор для `Extract`; nil — глобальные `otel.Get*` | игнорируются |
| `WithMiddleware(mw...)` | свои middleware (проверка подлинности и др.) после платформенных звеньев, перед mux, в порядке передачи; **nil-элемент — паника** при вызове опции | игнорируется |
| `WithCORSHeaders(allowed, exposed)` | заголовки протокола RPC в CORS (их отдаёт адаптер); не токен HTTP — паника | игнорируется |

Глобальные провайдеры OTel, пока `otel.Set*` не вызван, — делегаты: провайдер, заданный `otelx.Setup` после `New` и даже после `Start`, подхватывается. Исключение — `Fields()` глобального пропагатора для `Access-Control-Allow-Headers`: они читаются при сборке цепочки (первый `Handler` или `Start`), поэтому при включённом CORS вызывайте `otelx.Setup` до первого `Handler` или `Start`.

## Цепочка публичного сервера

Снаружи внутрь, порядок фиксирован и покрыт тестом:

1. **state** — маршрут из шаблона mux (имя спана, `http.route` и `route` в access-log известны даже при отказе проверки подлинности), `Stopping`, `Connection: close` после `Drain`.
2. **telemetry** — `Extract` пропагатора, спан SERVER `"{METHOD} {route}"`, метрики `http.server.request.duration` (бакеты 0.005…10 s плюс 30, 60, 120 s) и `http.server.active_requests`, заголовок `X-Trace-Id`.
3. **request-id** — входящий `X-Request-Id` (печатный ASCII, до 128 байт) или новый (16 байт hex), в ответ `X-Request-Id`, в логи — `request_id` через `logx`.
4. **access-log** — одна запись на запрос: `method`, `path` (без query), `route`, `status`, `code`, `duration`, `request_size`, `response_size`, `remote_addr`, `user_agent`, `err`. Тела и заголовки не пишутся; `path` и `user_agent` длиннее 512 байт обрезаются по границе символа с пометкой `…`. Уровень — `Outcome.Level`, если задан; иначе по `Outcome.Status`, если задан; иначе по статусу ответа: ≥ 500 — Error, ≥ 400 — Warn, иначе Info; ответ, оборванный до заголовков (статус 0), — Warn. `request_id` и `trace_id` попадают в записи, только если логгер создан `logx.New` из `go-platform-core`: его хендлер берёт `request_id` из ctx (`logx.With`), а `trace_id` и `span_id` — из спана в ctx. Логгер на обычном хендлере `slog` (`slog.New(slog.NewJSONHandler(...))`) их не пишет. Свой хендлер (например, мост OTel Logs) подключайте к логгеру `logx` опцией `logx.WithHandler`: он получает `request_id`, но не `trace_id` (мост OTel Logs берёт его из ctx сам).
5. **recover** — паника до заголовков: 500 без тела и без заголовков обработчика (`Set-Cookie`, `Location`, `Cache-Control` и др.; остаются `X-Request-Id`, `X-Trace-Id`, `Access-Control-*`, `Vary`, `Connection`); после заголовков — обрыв соединения или потока, чтобы клиент не принял обрезанный ответ за успешный. Стек — в лог.
6. **cors** — если задан `CORS_ALLOWED_ORIGINS`; preflight отвечается здесь, до проверки подлинности.
7. **`WithMiddleware`**.
8. **mux** (`Handle`, шаблоны Go 1.22+). Своего 404 нет.

Debug-сервер: только recover, без телеметрии и access-log — пробы не засоряют телеметрию.

## API для адаптеров RPC

Адаптер (Connect — `go-platform-connect`, или свой для другого рантайма) пользуется только публичным API:

| Нужда адаптера | API |
|---|---|
| смонтировать процедуры | `Server.Handle` (совпадает с `connecthttp.ServeMux`) |
| итог RPC при HTTP 200 (gRPC) | `SetOutcome(ctx, Outcome{Status, Code, Err, Level})` |
| стримы без дедлайнов сервера | `LongLived` |
| завершить стримы в начале остановки | `Stopping(ctx)` |
| атрибуты `rpc.*` в спан | `trace.SpanFromContext(ctx)` — спан ядра |
| заголовки протокола в CORS | `WithCORSHeaders` |

`Outcome.Err` пишется только в access-log: клиенту не уходит, в спан и метрики не попадает.

## Остановка и требования к сервису и чарту

При остановке `App`: хуки `OnShutdown` переводят `/readyz` в 503 и вызывают `srv.Drain` — HTTP/1 закрывает соединения после ответа (`Connection: close`), HTTP/2 получает GOAWAY и дорабатывает начатые потоки. Простаивающие соединения в паузе drain остаются открытыми и принимают запросы балансировщика; их закрывает `Shutdown` после паузы. После паузы drain `Stop` закрывает `Stopping`, ждёт активные запросы, за `min(1s, остаток/2)` до дедлайна отменяет их ctx и по дедлайну закрывает соединения.

- **`terminationGracePeriodSeconds`** — как в README `go-platform-core`: `DrainDelay` + `ShutdownTimeout` + сброс телеметрии + запас = **40s** при умолчаниях. `preStop` не нужен.
- **Порты:** публичный 8080, debug 8081. Пробы (`/livez`, `/readyz`, `/startupz`) и PodMonitor (`/metrics`) — на debug-порт.
- **`IdleTimeout` сервера** (120s) должен быть больше таймаута простоя балансировщика в сторону пода: простаивающее соединение первым закрывает балансировщик. Если первым закроет сервер, балансировщик может отправить запрос в уже закрытое соединение и ответить клиенту 502. Иначе поднимите `HTTP_IDLE_TIMEOUT` (или уменьшите таймаут балансировщика).
- **Debug-порт не публикуется** наружу (Service без него или NetworkPolicy): пробы выводят тексты ошибок проверок, pprof раскрывает внутренности процесса.

## Безопасность

- **Не обслуживайте `http.DefaultServeMux`.** Пакет `net/http/pprof`, который нужен debug-серверу, в `init` регистрирует обработчики профилей на `http.DefaultServeMux`. Библиотека его не обслуживает: и публичный, и debug-сервер работают на собственных mux (тест `TestPublicServerDoesNotServeDefaultServeMux`). Но если сервис сам вызовет `http.ListenAndServe(addr, nil)` или смонтирует `http.DefaultServeMux`, профили процесса станут доступны на этом порту. Регистрируйте маршруты через `srv.Handle`. Решение — [ADR 0003](docs/adr/0003-pprof-and-default-serve-mux.md).
- **Сервис на границе сети** (принимает запросы из интернета, а не от сервисов платформы) — `HTTP_IGNORE_REMOTE_CONTEXT=true`: чужому контексту трассировки, baggage и значениям пропагатора нельзя доверять. См. рецепт ниже.
- **`X-Forwarded-For` и `Forwarded` не разбираются:** `remote_addr` в access-log — адрес соединения (обычно балансировщика). Доверять ли прокси — решение сервиса: своё middleware через `WithMiddleware`.
- **Query не пишется** ни в access-log, ни в спан (`url.query` — сознательное отступление от semconv, [ADR 0002](docs/adr/0002-implementation-clarifications.md)): в нём бывают токены. Путь пишется — не кладите секреты в путь.
- **Клиенту не уходит ничего внутреннего:** паника — 500 без тела и без заголовков обработчика, `Outcome.Err` — только в access-log.
- **Лимит тела** ядро не ставит: у RPC его ставит адаптер (на сообщение), у обычного обработчика — `http.MaxBytesHandler` или `http.MaxBytesReader`.

## Рецепты

### Без модуля

Сервису, которому не нужны цепочка и drain, хватит `net/http` и `lifecycle.Func`:

```go
var p http.Protocols
p.SetHTTP1(true)
p.SetUnencryptedHTTP2(true) // h2c: gRPC без TLS
hs := &http.Server{
	Addr:              ":8080",
	Handler:           mux,
	Protocols:         &p,
	ReadHeaderTimeout: 5 * time.Second,
	ReadTimeout:       30 * time.Second,
	WriteTimeout:      60 * time.Second,
	IdleTimeout:       120 * time.Second,
}
app.Add("http", lifecycle.Func(
	func(ctx context.Context) error {
		ln, err := new(net.ListenConfig).Listen(ctx, "tcp", hs.Addr)
		if err != nil {
			return err
		}
		go func() { _ = hs.Serve(ln) }() // отказ Serve App не увидит
		return nil
	},
	func(ctx context.Context) error {
		if err := hs.Shutdown(ctx); err != nil {
			return errors.Join(err, hs.Close()) // дедлайн: рвём оставшиеся соединения
		}
		return nil
	},
))
```

Чего при этом нет: GOAWAY для HTTP/2 до `Shutdown` (клиенты gRPC продолжают слать запросы в уходящий под), отмены ctx запросов до дедлайна, `Failed`, телеметрии, request-id и access-log у обычных обработчиков.

### Connect без адаптера

В connect-go v2 генератор даёт только `Register<Svc>Handler(*connect.Server, impl)`. `Server.Handle` совпадает с `connecthttp.ServeMux`, поэтому монтирование — одна строка:

```go
cs := connect.NewServer()
ordersv1connect.RegisterOrdersServiceHandler(cs, svc)
connecthttp.Mount(srv, cs) // Connect, gRPC, gRPC-Web: шаблон на каждую процедуру
```

CORS для браузерных клиентов — заголовки протокола из `connectrpc.com/cors`:

```go
srv, err := httpserver.New(cfg.HTTP, httpserver.WithCORSHeaders(connectcors.AllowedHeaders(), connectcors.ExposedHeaders()))
```

**Стримы без адаптера обрываются** по `ReadTimeout`/`WriteTimeout` (в HTTP/2 — на поток), а остановку не замечают до отмены ctx. Возьмите адаптер `go-platform-connect` (стримы получают `LongLived` и завершаются по `Stopping`) или смонтируйте через свою обёртку mux — она снимает дедлайны со всех процедур сервиса, в том числе унарных:

```go
type longLivedMux struct{ srv *httpserver.Server }

func (m longLivedMux) Handle(pattern string, h http.Handler) {
	m.srv.Handle(pattern, httpserver.LongLived(h))
}

connecthttp.Mount(longLivedMux{srv}, streamingServer) // стрим сам следит за ctx и httpserver.Stopping(ctx)
```

Без адаптера gRPC-ошибки идут с HTTP 200: метрики, спаны и уровень access-log видят успех, пока код не сообщён через `SetOutcome`. Перехватчики (телеметрия RPC, перевод ошибок), health RPC, protovalidate и reflection — в отдельном модуле `go-platform-connect`.

### REST-пути из `google.api.http`

Транскодер vanguard ставит catch-all `"/"` и сопоставляет пути правил без префикса, поэтому — на под-mux со `StripPrefix`:

```go
rest := http.NewServeMux()
if err := vanguard.Mount(rest, cs); err != nil {
	return err
}
srv.Handle("/api/", http.StripPrefix("/api", rest))
```

Цепочка ядра покрывает и REST. vanguard — alpha и тянет `google.golang.org/grpc` в граф модулей; в золотой путь он не входит ([ADR 0001 шаблона](https://github.com/a1exv1/go-platform-template/blob/main/docs/adr/0001-api-proto-first.md): API только proto-first, без транскодирования). Рабочий пример — [examples/service](examples/service/main.go).

### Отдача файла потоком

```go
srv.Handle("GET /files/{id}", httpserver.LongLived(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	f, err := store.Open(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", `attachment; filename="report.csv"`)
	_, _ = io.Copy(w, f) // без буфера всего файла в памяти
})))
```

`LongLived` снимает `ReadTimeout`/`WriteTimeout` только с этого обработчика (о `WRITE_TIMEOUT` — в разделе «Переменные окружения»). Ошибка записи после заголовков статус уже не поменяет — её остаётся записать в лог.

### Границы бакетов

Умолчание `http.server.request.duration` — 0.005…10 s плюс 30, 60, 120 s. Свои границы — View SDK, в сервисе на `go-platform-otelx`:

```go
tel, err := otelx.Setup(ctx, cfg.OTel, info, otelx.WithView(sdkmetric.NewView(
	sdkmetric.Instrument{Name: "http.server.request.duration", Scope: instrumentation.Scope{Name: "github.com/a1exv1/go-platform-httpserver"}},
	sdkmetric.Stream{Aggregation: sdkmetric.AggregationExplicitBucketHistogram{
		Boundaries: []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 30, 300},
	}},
)))
```

### Сервис на границе сети

`HTTP_IGNORE_REMOTE_CONTEXT=true` меняет поведение публичного сервера:

- `Extract` не выполняется: ни контекст трассы, ни baggage, ни значения своего пропагатора не попадают в ctx;
- спан — новый корневой; присланный контекст трассы, если валиден, — только link; признак sampled клиента не действует;
- request-id всегда новый; присланный (печатный, до 128 байт) пишется в access-log как `client_request_id`;
- заголовки пропагатора не добавляются в `Access-Control-Allow-Headers`.

Заголовок доверенного фронтенда (API-шлюз, который сам ставит идентификатор) читает своё middleware:

```go
edgeID := func(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if id := r.Header.Get("X-Gateway-Request-Id"); id != "" {
			ctx = logx.With(ctx, slog.String("gateway_request_id", id))
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
srv, err := httpserver.New(cfg.HTTP, httpserver.WithMiddleware(edgeID))
```

### Request-id дальше по цепочке

Ядро само читает входящий `X-Request-Id`. Чтобы исходящие вызовы передавали его дальше, добавьте в пропагатор сервиса `Inject`:

```go
type requestIDPropagator struct{}

func (requestIDPropagator) Inject(ctx context.Context, c propagation.TextMapCarrier) {
	if id := httpserver.RequestID(ctx); id != "" {
		c.Set("X-Request-Id", id)
	}
}
func (requestIDPropagator) Extract(ctx context.Context, _ propagation.TextMapCarrier) context.Context {
	return ctx // входящий читает ядро
}
func (requestIDPropagator) Fields() []string { return []string{"X-Request-Id"} }

tel, err := otelx.Setup(ctx, cfg.OTel, info, otelx.WithPropagator(propagation.NewCompositeTextMapPropagator(
	propagation.TraceContext{}, propagation.Baggage{}, requestIDPropagator{})))
```

### Protovalidate и reflection

Перехватчик `connectrpc.com/validate` и `grpcreflect` подключаются к `connect.Server`; рецепты — в README модуля `go-platform-connect`.

## Направление импортов

`httpserver` импортирует из платформы только `go-platform-core` (`health`, `lifecycle`, `logx`); из OTel — только API (`otel`, `trace`, `metric`, `propagation`, `semconv`). Адаптеры RPC импортируют `httpserver`, но не наоборот. `internal/archtest` проверяет граф пакетов (без `connectrpc.com/`, `google.golang.org/protobuf`, `google.golang.org/grpc`, OTel SDK, `contrib`, Prometheus, `otelx`) и граф модулей (без Connect, protobuf и gRPC). SDK OTel есть в `go.mod` только ради тестов.

## Разработка

Нужен [Task](https://taskfile.dev) v3.55.0 или новее (без установки: `go run github.com/go-task/task/v3/cmd/task@v3.55.0 <задача>`).

```sh
task lint test   # после каждого изменения
task cover vuln  # перед релизом (cover читает .ci-out/coverage.out от test)
task --list      # все задачи
```

Общие задачи, версии инструментов и эталон конфига golangci-lint живут в [go-platform-ci](https://github.com/a1exv1/go-platform-ci): `Taskfile.yml` подключает его `taskfiles/go.yml` по тегу, CI вызывает его reusable workflow той же версии. При первом запуске Task спросит, доверять ли удалённому Taskfile (`--trusted-hosts github.com` — без вопроса); затем он берётся из кеша `.task/`. `.golangci.yml` собирается задачей `lint-config` из эталона и [.golangci.local.yml](.golangci.local.yml) и не коммитится.

`examples/` — отдельный модуль (`replace ../`): connect, protobuf и vanguard не попадают в `go.mod` библиотеки. Те же задачи запускаются в `examples/`; после правки `examples/testdata/proto` — `task generate` там же. Временные меры CI для второго модуля — [ADR 0004](docs/adr/0004-examples-module-ci.md).

Renovate (пресет `library` из go-platform-ci) обновляет версию go-platform-ci, а в `go.mod` открывает только PR `[SECURITY]` для уязвимых прямых зависимостей. Остальные зависимости поднимаются вручную (`task deps-outdated`, затем `go get <модуль>@<версия>` и `task tidy`), потому что каждая версия в `go.mod` становится минимальной для всех сервисов.

## Выпуск

Раздел `## [X.Y.Z] - <дата UTC>` и ссылки внизу `CHANGELOG.md` попадают в `main` через PR; когда CI на этом коммите зелёный, выпуск запускается кнопкой: Actions → `release` → Run workflow на `main` с `version: vX.Y.Z`. Тег и GitHub Release создаёт только этот workflow.

## Документы

- [Спецификация](docs/superpowers/specs/2026-12-20-httpserver-design.md)
- [План v0.1](docs/superpowers/plans/2026-12-20-httpserver-v0.1.md)
- [Решения (ADR)](docs/adr/): [0001 — проверенный стек](docs/adr/0001-verified-stack.md), [0002 — уточнения при реализации](docs/adr/0002-implementation-clarifications.md), [0003 — pprof и `DefaultServeMux`](docs/adr/0003-pprof-and-default-serve-mux.md), [0004 — CI модуля `examples/`](docs/adr/0004-examples-module-ci.md)
- [Соглашения платформы](https://github.com/a1exv1/go-platform-template/blob/main/docs/platform/conventions.md) (репозиторий `go-platform-template`)
- [CHANGELOG](CHANGELOG.md)

## Лицензия

MIT, см. [LICENSE](LICENSE).
