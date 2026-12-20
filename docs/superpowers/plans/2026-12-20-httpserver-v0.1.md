# go-platform-httpserver v0.1.0 Implementation Plan

Статус: выполнен, выпуск `v0.1.0`.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ядро HTTP-сервера платформы: публичный и debug-сервер как `lifecycle.Component` + `Failer`, общая цепочка middleware, остановка с drain, пример полного цикла.

**Architecture:** Один корневой пакет `httpserver` на `net/http`, `core` и OTel API; цепочка неэкспортируемых `func(http.Handler) http.Handler` вокруг внутреннего `http.ServeMux`. Пример — отдельный модуль `examples/` (Connect через `connecthttp.Mount`, vanguard, файл, debug).

**Tech Stack:** Go 1.26 (`go 1.26`), CI на 1.26.12 и 1.27.5; `github.com/a1exv1/go-platform-core` v0.4.0; `go.opentelemetry.io/otel` v1.48.0 (`trace`, `metric`, `propagation`, `semconv/v1.45.0/httpconv`); в тестах `go.opentelemetry.io/otel/sdk` и `sdk/metric` v1.48.0. Пример: `connectrpc.com/connect/v2` v2.2.0, `connectrpc.com/vanguard` v0.6.0.

**Spec:** `docs/superpowers/specs/2026-12-20-httpserver-design.md`; стек — `docs/adr/0001-verified-stack.md`.

## Global Constraints

- Модуль `github.com/a1exv1/go-platform-httpserver`, пакет `httpserver`, импорт `httpserver "github.com/a1exv1/go-platform-httpserver"`.
- В графе модулей нет `connectrpc.com/`, `google.golang.org/protobuf`, `google.golang.org/grpc`; в графе пакетов (без `_test`) нет ещё `go.opentelemetry.io/otel/sdk`, `go.opentelemetry.io/contrib`, `prometheus`, `otelx`, модулей платформы кроме `core`.
- Конфиг: теги `env` только с именем, без `envDefault`/`required`; нуль — умолчание; отрицательная длительность — выключено; `Validate` называет поле Go с префиксом `httpserver: `.
- Опции: nil-значение = отсутствие опции; недопустимое значение — паника в функции опции.
- Логи только `*Context`-методами внедрённого логгера; события жизненного цикла и access-log, тела и заголовки не логируются.
- Тесты: табличные, `t.Parallel()`, `-race`, без `time.Sleep`; сервер на `127.0.0.1:0`; h2c-клиент — `http.Transport{Protocols: p}` с `p.SetUnencryptedHTTP2(true)`.
- Godoc, README, CHANGELOG, ADR — на русском; коммиты — Conventional Commits на английском; перед каждым коммитом `git diff --cached | grep -nE '/Users/|<работодатель и его библиотеки из CLAUDE.local.md>'` — пусто.
- Коммиты делаются только с согласия пользователя (CLAUDE.md); push, PR, тег — отдельный список пользователю.
- После каждой задачи: `task lint test` зелёные.

## Review Focus

1. **Запрос, пришедший во время `Stop` по уже открытому h2c-соединению** — дорабатывается или получает отказ потока, но не обрыв соединения с активными потоками. Тест в Task 4.
2. **Обработчик, игнорирующий ctx, при истечении бюджета `Stop`** — `Stop` всё равно возвращается до дедлайна (`Close`). Тест в Task 3.
3. **`X-Request-Id` с управляющими символами или 10 КБ** — не попадает в лог и ответ, создаётся новый. Тест в Task 6.
4. **Шаблон с хостом и методом (`"GET api.local/files/{id}"`) и запрос HEAD** — `http.route` = `/files/{id}`, имя спана `HEAD /files/{id}`. Тест в Task 8.
5. **Preflight от чужого источника и `OPTIONS` без `Access-Control-Request-Method`** — без CORS-заголовков, второй уходит в mux как обычный запрос. Тест в Task 9.

---

### Task 1: Инфраструктура репозитория и устаревшее

**Files:**
- Create: `go.mod`, `doc.go`, `LICENSE` (MIT, `Copyright (c) 2026 Aleksandr Vilkov`), `CHANGELOG.md` (Keep a Changelog, `## [Unreleased]`), `README.md` (каркас по образцу `otelx`: назначение, установка, ссылки на спецификацию, соглашения, ADR), `CLAUDE.md` (по образцу `otelx`: модуль, хостинг GitHub, ссылки на соглашения в `go-platform-template`, правила работы, «ядро не импортирует connect»), `Taskfile.yml`, `.github/workflows/ci.yml`, `.github/workflows/release.yml`, `renovate.json`, `.golangci.local.yml`, `internal/archtest/archtest_test.go`
- Delete: `docs/platform/` (требования уже в спецификации)
- Не трогать: начало `.gitignore` (эталон)

**Interfaces:**
- Produces: модуль с пустым пакетом `httpserver` (`doc.go`), задачи `task lint test test-integration tidy-check vuln`.

- [x] **Step 1:** `git fetch && git switch -c chore/repo-infrastructure origin/main`.
- [x] **Step 2:** Скопировать с правкой имён из `../go-platform-otelx`: `Taskfile.yml` (include `go-platform-ci` `?ref=v0.5.0`), `ci.yml`, `release.yml`, `renovate.json` (пресет `library#v0.5.0`). В `ci.yml` пока один вызов `go-library.yml@v0.5.0`.
- [x] **Step 3:** `go.mod`: `module github.com/a1exv1/go-platform-httpserver`, `go 1.26.0`, `require github.com/a1exv1/go-platform-core v0.4.0` (появится после первого импорта; до этого — только директивы).
- [x] **Step 4: archtest (падающий).** По образцу `otelx/internal/archtest`: `go list -deps -json` по `module` (без тестов) и `go list -m all`. Тесты:
  - `TestRootPackageExists` — пакет `github.com/a1exv1/go-platform-httpserver` есть, иначе `t.Fatal`;
  - `TestNoForbiddenPackages` — ни одна зависимость корня не начинается с `connectrpc.com/`, `google.golang.org/protobuf`, `google.golang.org/grpc`, `go.opentelemetry.io/otel/sdk`, `go.opentelemetry.io/contrib`, `github.com/prometheus/`, `github.com/a1exv1/go-platform-otelx`, `github.com/a1exv1/go-platform-` (кроме `-core` и самого модуля);
  - `TestNoForbiddenModules` — в `go list -m all` нет `connectrpc.com/`, `google.golang.org/protobuf`, `google.golang.org/grpc`;
  - `TestCoreImported` (корень зависит от `github.com/a1exv1/go-platform-core/health`) в Task 1 не пишется: его добавляет Task 10, когда импорт появится.
- [x] **Step 5:** `.golangci.local.yml`: правило `local-httpserver` (lax, `$all`, `!$test`) — deny `connectrpc.com`, `google.golang.org/protobuf`, `google.golang.org/grpc`, `go.opentelemetry.io/otel/sdk`, `go.opentelemetry.io/contrib`, `github.com/prometheus/client_golang`, `github.com/a1exv1/go-platform-otelx`, `github.com/a1exv1/go-platform-pg`, `github.com/a1exv1/go-platform-connect` с `desc` на русском.
- [x] **Step 6:** Удалить `docs/platform/`, переписать `CLAUDE.md`, `README.md`; ADR 0001 уже есть. Проверить `git ls-files | grep -iE 'ds_store|\.env$|\.idea|\.vscode'` — пусто.
- [x] **Step 7:** `task lint test tidy-check vuln` — зелёные (archtest проходит на пустом пакете).
- [x] **Step 8: Commit** (с согласия): `chore: set up repository infrastructure` — спецификация, ADR, план входят сюда же.

### Task 2: Config, умолчания, Validate

**Files:** Create `config.go`, `config_test.go`, `errors.go`.

**Interfaces:**
- Produces: `type Config`, `type CORSConfig` (поля и теги — спецификация, раздел «API»), `func (c Config) Validate() error`, неэкспортируемая `func (c Config) withDefaults(addr string) Config`, константы `defaultAddr = ":8080"`, `defaultDebugAddr = ":8081"`, `ErrAlreadyStarted = errors.New("httpserver: already started")`.

- [x] **Step 1: тест** `TestConfigDefaults`: `Config{}.withDefaults(defaultAddr)` → `Addr ":8080"`, `ReadHeaderTimeout 5s`, `ReadTimeout 30s`, `WriteTimeout 60s`, `IdleTimeout 120s`, `MaxHeaderBytes 1<<20`; отрицательные `ReadTimeout/WriteTimeout/IdleTimeout` остаются отрицательными.
- [x] **Step 2: тест** `TestConfigValidate` (таблица): `{}` — nil; `ReadHeaderTimeout: -1` → ошибка содержит `ReadHeaderTimeout`; `MaxHeaderBytes: -1` → `MaxHeaderBytes`; `CORS.AllowedOrigins: {"example.com"}` → `CORS.AllowedOrigins`; `{"https://a.example:8443"}` — nil; `{"*"}` — nil; `{"*"}` + `AllowCredentials` → ошибка; `AllowedHeaders: {""}`, `{"X Bad"}` → `CORS.AllowedHeaders`; `AllowedMethods: {"PUT"}` — nil; `{"P T"}` → ошибка. Все ошибки начинаются с `httpserver: `, `errors.Join` всех нарушений.
- [x] **Step 3:** реализовать; источник — `url.Parse` + схема `http`/`https`, пустой путь, без query; токен — RFC 9110 tchar.
- [x] **Step 4:** `task test` — PASS. **Commit:** `feat(config): add server config with defaults and validation`.

### Task 3: Server — Start, Stop, Failed, Handle

**Files:** Create `server.go`, `options.go`, `server_test.go`, `lifecycle_test.go`.

**Interfaces:**
- Consumes: Task 2.
- Produces: `type Server`, `New(cfg Config, opts ...Option) (*Server, error)`, `(*Server).Handle(pattern string, h http.Handler)`, `Start(ctx) error`, `Stop(ctx) error`, `Failed() <-chan error`, `Addr() net.Addr`, `Handler() http.Handler`; `type Option func(*options)`, `WithLogger`. Внутри: `options` с полями под Task 6–9; `s.chain []func(http.Handler) http.Handler` собирается в `Start`/`Handler()` один раз; `s.baseCtx, s.cancelBase`; `s.stopping chan struct{}`.

- [x] **Step 1: тесты** (`lifecycle_test.go`):
  - `TestServeAndStop`: `Handle("GET /ok", …)`, `Start`, GET → 200, `Stop` → nil, повторный `Stop` → nil.
  - `TestStartBusyPort`: занять порт `net.Listen`, `Addr` = он → `Start` ошибка.
  - `TestStartTwice` → `errors.Is(err, ErrAlreadyStarted)`.
  - `TestHandleAfterStartPanics`.
  - `TestStopWithoutStart` → nil.
  - `TestStopWaitsActiveRequest`: обработчик ждёт канал `release`; запрос в горутине; дождаться входа в обработчик; `Stop(ctx 5s)` в горутине; закрыть `release`; ответ 200, `Stop` nil.
  - `TestStopCancelsThenCloses` (Review Focus 2): обработчик `select { <-r.Context().Done(): закрыть canceled; <-forever }`; затем игнорирует ctx (`<-forever`). `Stop(ctx 2s)`: `canceled` закрыт; `Stop` вернулся до дедлайна + 50мс, ошибка `errors.Is(err, context.DeadlineExceeded)`.
  - `TestFailedOnServeError`: тестовый хук `newListener` (неэкспортируемое поле) отдаёт listener, чей `Accept` возвращает ошибку → `Failed()` получает не-nil; после `Stop` второй сервер с тем же хуком: ошибка после `Stop` в канал не пишется.
  - `TestServerImplementsLifecycle`: `var _ lifecycle.Component`, `lifecycle.Failer`.
- [x] **Step 2:** запустить — FAIL (нет типов).
- [x] **Step 3:** реализовать по спецификации, раздел «Жизненный цикл»; `http.Server{Protocols: HTTP1+UnencryptedHTTP2, ReadHeaderTimeout…, BaseContext: func(net.Listener) context.Context { return s.baseCtx }, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}`. Отрицательные таймауты → 0 в `http.Server`. Алгоритм `Stop` с `g = min(1s, (D−now)/2)`:

```go
// D — дедлайн ctx. Без дедлайна: шаг 2 до ctx.Done(), шаги 3–4 сразу.
close(s.stopping)
if shutdown(D-g) == nil { return wait() }
s.cancelBase()
if shutdown(D-g/2) == nil { return wait() }
s.srv.Close(); waitServeUntil(D)
return fmt.Errorf("httpserver: stop: forced close: %w", context.DeadlineExceeded)
```

- [x] **Step 4:** `task test` — PASS (×20 с `-count=20 -race` для `TestStop*`). **Commit:** `feat: add server lifecycle with graceful stop`.

### Task 4: Drain

**Files:** Create `drain.go`, `drain_test.go`. Modify `server.go` (звено state ставит `Connection: close`).

**Interfaces:**
- Produces: `(*Server).Drain()`.

- [x] **Step 1: тесты:**
  - `TestDrainHTTP1`: после `Drain` ответ HTTP/1.1 имеет `Connection: close`; `resp.Close == true`.
  - `TestDrainH2CGoAway`: h2c-клиент; поток A висит в обработчике; `Drain()`; запрос B по тому же соединению (`httptrace` `Reused==true`) получает ответ; поток A отпускается и получает 200; запрос C — `Reused==false` (новое соединение после GOAWAY).
  - `TestDrainDuringStop` (Review Focus 1): поток A висит; `Drain`, затем `Stop(5s)` в горутине; запрос B по тому же соединению — 200 или ошибка потока `REFUSED_STREAM`/GOAWAY, но поток A получает 200.
  - `TestDrainIdempotentAndSafe`: `Drain` до `Start`, дважды, после `Stop` — без паники.
- [x] **Step 2:** FAIL. **Step 3:** реализовать (флаг `atomic.Bool` + `SetKeepAlivesEnabled(false)` под мьютексом сервера). **Step 4:** PASS на `go1.26` и `go1.27` (`GOTOOLCHAIN=go1.26.12 go test -race -run Drain ./...`). **Commit:** `feat: add drain with connection close and http2 goaway`.

> Примечание после выпуска: реализация отличается от шага 3. После финального ревью `Drain` не вызывает `SetKeepAlivesEnabled(false)`, а только ставит флаг для `Connection: close` — см. [ADR 0002, пункт 14](../../adr/0002-implementation-clarifications.md). План оставлен как был.

### Task 5: LongLived и Stopping

**Files:** Create `longlived.go`, `longlived_test.go`. Modify state-звено: ctx несёт `s.stopping`.

**Interfaces:**
- Produces: `func LongLived(h http.Handler) http.Handler`, `func Stopping(ctx context.Context) <-chan struct{}`.

- [x] **Step 1: тесты:**
  - `TestLongLivedSurvivesWriteTimeout` (HTTP/1 и h2c): `WriteTimeout: 200ms`; обработчик пишет первый кусок, `Flush`, ждёт канал `more`; тест читает первый кусок и закрывает `more` через `time.AfterFunc(400ms)`; обработчик пишет второй кусок. С `LongLived` тело дочитано полностью; без него — ошибка чтения тела.
  - `TestStopping`: обработчик `select <-Stopping(ctx)` → пишет `"stopping"`; `Stop` → ответ `"stopping"`, `Stop` nil.
  - `TestStoppingWithoutServer`: `Stopping(context.Background()) == nil`.
- [x] **Step 2–4:** FAIL → реализовать (`http.NewResponseController(w).SetReadDeadline(time.Time{})`, `SetWriteDeadline(time.Time{})`, ошибки `ErrNotSupported` игнорируются) → PASS. **Commit:** `feat: add LongLived and Stopping`.

> Задержка 400ms в тесте — единственное реальное ожидание: таймаут сервера нельзя подменить часами. Это не `time.Sleep`, а `time.AfterFunc` в сценарии; допустимо и записано в комментарии теста.

### Task 6: Состояние запроса, маршрут, Outcome, request-id

**Files:** Create `request.go` (state, `SetOutcome`, `Outcome`, `RequestID`), `requestid.go`, `request_test.go`, `requestid_test.go`.

**Interfaces:**
- Produces: `type Outcome struct{ Status int; Code string; Err error; Level slog.Leveler }`, `func SetOutcome(ctx, Outcome)`, `func RequestID(ctx) string`; неэкспортируемые `type requestState struct{ mu sync.Mutex; outcome Outcome; route string; stopping <-chan struct{}; requestID, clientRequestID string }`, `func stateFrom(ctx) *requestState`, `func routeOf(pattern string) string` (отрезает метод и хост).

- [x] **Step 1: тесты:**
  - `TestRouteOf`: `"GET /files/{id}"`→`/files/{id}`; `"GET api.local/files/{id}"`→`/files/{id}`; `"/x/"`→`/x/`; `"api.local/"`→`/`; `""`→`""`.
  - `TestRouteKnownBeforeMiddleware`: `WithMiddleware` читает маршрут через тестовый доступ к `stateFrom(ctx).route` и отвечает 401 → в состоянии `/files/{id}`.
  - `TestSetOutcomeConcurrent`: 50 горутин `SetOutcome` с разными `Code`; итог — одно из значений; `-race` чист; `Err` не появляется в теле ответа.
  - `TestSetOutcomeWithoutServer`: не паникует.
  - `TestRequestID` (таблица, Review Focus 3): входящий `abc-123` → тот же в ответе и `RequestID`; `"a\x01b"`, 129 байт, пусто → новый 32 hex-символа; ответ всегда `X-Request-Id`; `RequestID(context.Background()) == ""`.
- [x] **Step 2–4:** FAIL → реализовать: state-звено вызывает `s.mux.Handler(r)` для шаблона; request-id — `crypto/rand` 16 байт, `hex`; в ctx — `logx.With(ctx, slog.String("request_id", id))` → PASS. **Commit:** `feat: add request state, route, outcome and request id`.

### Task 7: Recover и access-log

**Files:** Create `recover.go`, `accesslog.go`, `recover_test.go`, `accesslog_test.go`; `internal/respwriter/` — обёртка `ResponseWriter` со статусом, размером, `wroteHeader`, `Unwrap()` (для `ResponseController`).

**Interfaces:**
- Consumes: Task 6 (`requestState`).
- Produces: `respwriter.Wrap(w http.ResponseWriter) *respwriter.Writer` с `Status() int`, `Written() int64`, `WroteHeader() bool`, `Unwrap() http.ResponseWriter`; `Flush`, `Hijack` проксируются через `ResponseController` (`Unwrap`).

- [x] **Step 1: тесты:**
  - `TestRecoverBeforeHeaders`: паника → 500, пустое тело, в логе запись Error со `stack`, access-log `err` с текстом паники.
  - `TestRecoverAfterHeaders`: `WriteHeader(200)`, `Write`, `Flush`, паника → клиент получает ошибку чтения тела (HTTP/1: `unexpected EOF`; h2c: ошибка потока), стек в логе.
  - `TestRecoverAbortHandler`: `panic(http.ErrAbortHandler)` → обрыв, стек не логируется.
  - `TestAccessLog` (таблица, `slog` в буфер JSON): 200 → Info; 404 → Warn; 503 → Error; 200 + `SetOutcome{Status: 503, Code: "unavailable", Err: e}` → Error, `code=unavailable`, `err` есть; `SetOutcome{Status: 501, Code: "unimplemented", Level: slog.LevelWarn}` → Warn; поля `method, path, route, status, duration, request_size, response_size, remote_addr, user_agent, request_id`; `path` для `/x?token=s` — `/x`; в записи нет `token`, тела и заголовков.
- [x] **Step 2–4:** FAIL → реализовать → PASS. **Commit:** `feat: add panic recovery and access log`.

### Task 8: Телеметрия

**Files:** Create `telemetry.go`, `telemetry_test.go`. Modify `options.go`: `WithTracerProvider`, `WithMeterProvider`, `WithPropagator`; `config.go` уже содержит `IgnoreRemoteContext`.

**Interfaces:**
- Produces: звено telemetry; `var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10, 30, 60, 120}`; заголовок `X-Trace-Id`.

- [x] **Step 1: тесты** (SDK: `tracetest.NewSpanRecorder`, `sdkmetric.NewManualReader`):
  - `TestSpanNameAndRoute` (Review Focus 4): `"GET api.local/files/{id}"` + HEAD → спан `HEAD /files/{id}`, `http.route=/files/{id}`, kind SERVER; без маршрута (404) → `GET`, без `http.route`.
  - `TestErrorType`: 503 → `error.type="503"`, статус спана Error; `SetOutcome{Status: 404, Code: "not_found"}` при HTTP 200 → `error.type="not_found"`, статус спана Unset; `Outcome.Status: 500` → Error.
  - `TestMetrics`: `http.server.request.duration` с границами `durationBuckets`, атрибуты `http.request.method`, `http.route`, `http.response.status_code`; `http.server.active_requests` 1 во время запроса, 0 после.
  - `TestTraceIDHeader`: `X-Trace-Id` = trace_id спана.
  - `TestExtractCustomPropagator`: собственный пропагатор (поле `X-Tenant` → ключ ctx) через `WithPropagator`; обработчик видит значение; родитель спана — присланный `traceparent`.
  - `TestIgnoreRemoteContext`: `IgnoreRemoteContext: true` — значения `X-Tenant` в ctx нет; trace_id ответа ≠ присланному; присланный `traceparent` с `sampled=00` при `AlwaysSample` → спан записан; у спана link на присланный контекст; `X-Request-Id: client-1` → новый id в ответе, в access-log `client_request_id=client-1`.
- [x] **Step 2–4:** FAIL → реализовать (`httpconv.NewServerRequestDuration(meter, metric.WithExplicitBucketBoundaries(durationBuckets...))`, `httpconv.NewServerActiveRequests`; при `IgnoreRemoteContext` — `Extract` в отдельный ctx только ради `trace.SpanContextFromContext` для link, сам ctx отбрасывается; спан `trace.WithNewRoot()`) → PASS. **Commit:** `feat: add otel tracing, metrics and context extraction`.

### Task 9: CORS

**Files:** Create `cors.go`, `cors_test.go`. Modify `options.go`: `WithCORSHeaders(allowed, exposed []string)`, `WithMiddleware`.

- [x] **Step 1: тесты** (Review Focus 5):
  - выключен (пусто) — preflight идёт в mux (405/404), заголовков нет;
  - preflight разрешённого источника → 204, `Access-Control-Allow-Origin: <origin>`, `Allow-Methods` ⊇ `AllowedMethods`, `Allow-Headers` ⊇ `WithCORSHeaders.allowed` ∪ `propagator.Fields()` ∪ `X-Request-Id` ∪ `AllowedHeaders`, `Max-Age: 7200`, `Vary` с тремя значениями; обработчик и `WithMiddleware` не вызваны;
  - preflight чужого источника → без `Access-Control-*`;
  - `OPTIONS` без `Access-Control-Request-Method` → в mux;
  - обычный GET разрешённого источника → `Allow-Origin`, `Expose-Headers` ⊇ `X-Request-Id, X-Trace-Id` ∪ exposed, `Vary: Origin`;
  - `*` → `Access-Control-Allow-Origin: *`; `AllowCredentials` → `Access-Control-Allow-Credentials: true`;
  - `IgnoreRemoteContext` → `propagator.Fields()` отсутствуют.
- [x] **Step 2–4:** FAIL → реализовать → PASS. Тест порядка цепочки `TestChainOrder`: звенья пишут метку в общий срез через тестовый хук — порядок state, telemetry, request-id, access-log, recover, cors, user, mux. **Commit:** `feat: add cors and user middleware`.

### Task 10: Debug-сервер

**Files:** Create `debug.go`, `debug_test.go`.

**Interfaces:**
- Produces: `NewDebug(cfg Config, h *health.Health, metrics http.Handler, opts ...Option) (*Server, error)`.

- [x] **Step 1: тесты:** `/livez`, `/readyz`, `/startupz` до `MarkStarted` (startup 503) и после; `/readyz` 503 после `MarkShuttingDown`; `/metrics` при nil → 404, при обработчике → его тело; `/debug/pprof/` 200, `/debug/pprof/goroutine?debug=1` 200; `/debug/pprof/profile?seconds=1` при `WriteTimeout: 500ms` дочитывается (LongLived); `NewDebug(cfg, nil, …)` — паника; адрес по умолчанию `:8081` (через `Config{}` и проверку поля после `withDefaults`); access-log не пишется; `TestCoreImported` в archtest включается.
- [x] **Step 2–4:** FAIL → реализовать (цепочка — только recover) → PASS. **Commit:** `feat: add debug server with probes, metrics and pprof`.

### Task 11: Пример полного цикла (`examples/`)

**Files:** Create `examples/go.mod` (`module github.com/a1exv1/go-platform-httpserver/examples`, `replace github.com/a1exv1/go-platform-httpserver => ../`), `examples/buf.yaml`, `examples/buf.gen.yaml`, `examples/testdata/proto/example/v1/files.proto` (сервис `FilesService`: `GetFile` с `option (google.api.http) = { get: "/v1/files/{id}" }` и `idempotency_level = NO_SIDE_EFFECTS`; `Slow` — унарный, ждёт сигнала теста), `examples/gen/...` (сгенерированный код закоммичен), `examples/service/main.go` (сборка `run(ctx, cfg) error`), `examples/service/main_test.go`, `examples/Taskfile.yml` (include ci, задача `generate`: `buf generate`). Modify `.github/workflows/ci.yml`: второй job `examples` с `working-directory: examples` и `artifact-prefix: examples-`; `ci-ok` ждёт оба.

- [x] **Step 1: тест** `TestFullCycle`: `run` в горутине с `ctx, cancel`; адреса `127.0.0.1:0` (адреса получить из колбэка `onStarted(httpAddr, debugAddr)`); запросы:
  - Connect JSON POST по HTTP/1.1 (`curl`-форма: `Content-Type: application/json`) → 200;
  - Connect-клиент `connecthttp.NewTransport` (Connect) → ок;
  - gRPC по h2c (`connecthttp.WithGRPC()`) → ок;
  - REST `GET /api/v1/files/42` (vanguard) → 200 JSON;
  - файл `GET /files/report.csv` → `Content-Disposition: attachment; filename="report.csv"`, `Content-Type: text/csv`, тело совпадает;
  - собственный пропагатор: значение заголовка видно в обработчике Connect и в обработчике файла;
  - запустить `Slow` (висит), `cancel()` → `/readyz` 503 (опросом без sleep: повтор до 503 с `time.NewTicker(10ms)` и общим таймаутом 5s), отпустить `Slow` → он получает ответ; `run` возвращает nil.
- [x] **Step 2–4:** сгенерировать код (`buf` из `platform-ci tool run buf`, иначе `go run github.com/bufbuild/buf/cmd/buf@<версия из манифеста ci>`), реализовать `run` (`lifecycle.New(ServicePreset, WithDrainDelay(100ms), WithShutdownTimeout(5s), OnStarted(hl.MarkStarted), OnShutdown(hl.MarkShuttingDown), OnShutdown(srv.Drain))`; vanguard на под-mux, `srv.Handle("/api/", sub)`; `connecthttp.Mount(srv, cs)`; обработчик файла с `LongLived`) → `cd examples && task lint test tidy-check` PASS. Проверить, что `go list -m all` корня по-прежнему без `connectrpc.com/` (archtest). **Commit:** `test(examples): add full lifecycle example with connect and rest`.

### Task 12: Документация, примеры godoc, выпуск

**Files:** Modify `README.md`, `CHANGELOG.md`, `doc.go`; Create `example_test.go`, `example_service_test.go`.

- [x] **Step 1:** `Example` (сервер, `Handle`, `Start/Stop` на `127.0.0.1:0`, `// Output:`), `ExampleNewDebug`, `ExampleLongLived`, `ExampleSetOutcome`, `Example_service` (сборка с `lifecycle.App`, как во фрагменте спецификации, без сигналов).
- [x] **Step 2:** README: назначение; `go get`; пример; таблица переменных (`ADDR`, `READ_HEADER_TIMEOUT`, `READ_TIMEOUT`, `WRITE_TIMEOUT`, `IDLE_TIMEOUT`, `MAX_HEADER_BYTES`, `IGNORE_REMOTE_CONTEXT`, `CORS_ALLOWED_ORIGINS`, `CORS_ALLOWED_METHODS`, `CORS_ALLOWED_HEADERS`, `CORS_EXPOSED_HEADERS`, `CORS_ALLOW_CREDENTIALS`; префиксы `HTTP_`, `DEBUG_`); остановка и чарт; рецепты из спецификации (без модуля, Connect без адаптера с оговоркой о стримах, REST через vanguard, файл, бакеты через View, сервис на границе сети, request-id дальше пропагатором, `WriteTimeout`, protovalidate и reflection — ссылкой на `go-platform-connect`); направление импортов; ссылки на спецификацию, ADR.
- [x] **Step 3:** `CHANGELOG.md` `## [0.1.0] - <дата UTC выпуска>` со списком API.
- [x] **Step 4:** полный прогон `task lint test test-integration tidy-check vuln` в корне и в `examples/`; ревью (`superpowers:requesting-code-review`), исправить найденное.
- [x] **Step 5: Commit** `docs: add readme, changelog and examples for v0.1.0`. Список действий вне рабочей копии — пользователю (push веток, PR, слияние, выпуск `v0.1.0` workflow `release`, защита `main`, Renovate).
