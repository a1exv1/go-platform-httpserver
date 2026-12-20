# go-platform-httpserver — дизайн

Статус: утверждена · 2026-12-20 (сессия `go-platform-template`)

Общие правила (стиль API, конфиг, ошибки, тесты, CI) — в [соглашениях платформы](https://github.com/a1exv1/go-platform-template/blob/main/docs/platform/conventions.md). Здесь они не повторяются, но обязательны. Проверенные версии и поведение зависимостей — [ADR 0001](../../adr/0001-verified-stack.md).

## Зачем

Каждый сервис платформы слушает порт: принимает RPC, иногда — обычный HTTP (файлы, вебхуки, редиректы OAuth), и отдаёт пробы, метрики и pprof на внутреннем порту. Без общей библиотеки каждый сервис заново решает одни и те же вопросы и обычно ошибается в одних и тех же местах:

- нет таймаутов (slowloris), или они рвут стримы;
- остановка обрывает активные запросы, а клиенты HTTP/2 и gRPC продолжают слать запросы в под, который уходит;
- телеметрия, логи и проброс контекста есть у RPC, но не у обычных обработчиков;
- `/health` всегда отвечает OK.

`httpserver` закрывает это для любого сервиса на `core`. Модуль нейтрален к транспорту RPC ([ADR 0007 шаблона](https://github.com/a1exv1/go-platform-template/blob/main/docs/adr/0007-contracts-vs-golden-path.md)): он принимает `http.Handler`. Транспорт золотого пути, connect-go v2, подключается адаптером из отдельного модуля `go-platform-connect` (пакет `connectx`); адаптер пользуется только публичным API ядра. Поэтому адаптер другого рантайма встаёт рядом на том же API.

## Цели

- Публичный сервер и debug-сервер подключаются к `lifecycle.App` в несколько строк и правильно останавливаются в Kubernetes: `/readyz` 503, `Connection: close` и GOAWAY, доработка активных запросов, отмена долгих, принудительное закрытие по дедлайну.
- Один порт, HTTP/1.1 и h2c: на нём работают Connect, gRPC и gRPC-Web.
- Общая цепочка для любого `http.Handler`: восстановление после паники, телеметрия OTel с `Extract` пропагатора, request-id, `X-Trace-Id`, access-log, CORS, место для проверки подлинности.
- Публичные точки для адаптеров RPC: итог запроса (`SetOutcome`), начало остановки (`Stopping`), снятие дедлайнов (`LongLived`), заголовки CORS протокола (`WithCORSHeaders`).
- Безопасные умолчания: таймауты, лимит заголовков, ничего внутреннего клиенту.
- Рецепт «то же без модуля» умещается на экран.

## Не цели

- **Адаптер Connect** — модуль `go-platform-connect`, своя спецификация. В графе модулей ядра нет `connectrpc.com/...` и `google.golang.org/protobuf`.
- **TLS.** Его завершает ingress или mesh.
- **Реализации проверки подлинности** (JWT, mTLS, сессии): только место в цепочке (`WithMiddleware`).
- **Лимит размера тела.** У RPC его ставит адаптер (по сообщению), у обычного обработчика — `http.MaxBytesHandler` или `http.MaxBytesReader` в нём самом: общий лимит сломал бы загрузку файлов и стримы.
- **Reflection, REST-транскодирование, WebSocket.** Ещё один `http.Handler`; рецепты в README и `examples/`. Транскодер в золотой путь не входит.
- **Клиенты к другим сервисам.** Требования к будущему модулю исходящих вызовов: `Inject` пропагатора (ADR 0012 шаблона); отключение проброса для клиента внешней системы (опция с пустым пропагатором); таймауты на вызов и на соединение по умолчанию; та же телеметрия и те же правила логов, что у сервера.
- **Разбор `X-Forwarded-For` и `Forwarded`.** `remote_addr` в access-log — адрес соединения. Доверять ли прокси — тот же вопрос доверия, что и к контексту; кому нужно — своё middleware (`WithMiddleware`).
- **Опция границ бакетов.** Умолчание в коде; меняются через View SDK (рецепт в README).

## Анти-цели

Библиотека провалена, даже если работает, когда:

- в графе модулей есть `connectrpc.com/...`, `google.golang.org/protobuf`, `google.golang.org/grpc`, `otelx`, Prometheus-клиент или `go.opentelemetry.io/contrib`;
- штатный деплой обрывает начавшиеся запросы, или клиенты gRPC получают `UNAVAILABLE`;
- клиент видит текст внутренней ошибки или стек паники;
- адаптеру RPC нужен доступ к внутренностям ядра;
- есть глобальные реестры, `init()`, чтение окружения из библиотеки.

## Подходы

### Устройство

| Подход | Суть | Решение |
|---|---|---|
| Сервер вокруг Connect | один тип, внутри `connect.Server` | нет: ADR 0007 шаблона |
| **Ядро на `http.Handler`, адаптер RPC — отдельный модуль** | ядро: слушатель, таймауты, остановка, цепочка, debug; адаптер: перехватчики, перевод ошибок, health RPC | **выбрано** |
| Фреймворк (kratos, gin) | готовый сервер с роутером | нет: принцип платформы |

### Где живёт адаптер Connect

Замер — [ADR 0001](../../adr/0001-verified-stack.md), «Замер графа». Рассматривались подпакет `connectx` этого модуля (у потребителя ядра без Connect `go.mod` и бинарь те же, но в `go list -m all` +5 модулей), отдельный репозиторий и вложенный модуль (общий CI выпускает только теги корня). **Решение — отдельный репозиторий `go-platform-connect`:** адаптер выполняет критерий ADR 0006 шаблона сразу по нескольким пунктам (типы `connect` в API, заменяемый стек, свои внешние модули), сервис на grpc-go, которому нужны только остановка и debug-сервер, не должен видеть Connect в графе, а будущий адаптер другого рантайма встаёт рядом симметрично.

### Телеметрия

| Вариант | Решение |
|---|---|
| `otelhttp` | нет: модуль `contrib` (по соглашениям — только у `otelx`), границы бакетов не задаются |
| **своё middleware на OTel API и `semconv/v1.45.0/httpconv`** | **выбрано**: один спан на запрос, бакеты под долгие запросы, только разрешённые зависимости. Адаптер дописывает атрибуты `rpc.*` в тот же спан через `trace.SpanFromContext(ctx)` |

### Drain

`Drain` = флаг + заголовок `Connection: close` в каждом следующем ответе. HTTP/1 закрывает соединение после такого ответа; сервер HTTP/2 по нему шлёт GOAWAY `NO_ERROR` и дорабатывает потоки. Простаивающие соединения `Drain` не трогает: в паузе drain балансировщик ещё шлёт по ним запросы, каждый получает ответ с `Connection: close`, а оставшиеся простаивающие закрывает `Shutdown` после паузы. Отвергнуто:

- ранний `Shutdown` — закрывает слушатель до конца паузы drain, а балансировщики ещё шлют новые соединения;
- `SetKeepAlivesEnabled(false)` — сразу закрывает простаивающие соединения HTTP/1, хотя балансировщик ещё может отправить по ним запрос: запрос в пути получает сброс, и прокси без повтора отвечает на POST 502. В HTTP/2 GOAWAY он к тому же не шлёт ([golang/go#26303](https://github.com/golang/go/issues/26303), ADR 0001). Исправлено на финальном ревью, [ADR 0002](../../adr/0002-implementation-clarifications.md).

## Пакеты

| Пакет | Импортирует | Назначение |
|---|---|---|
| `httpserver` (корень) | stdlib, `core/health`, `core/lifecycle` (проверка интерфейсов), `core/logx`, OTel API (`otel`, `trace`, `metric`, `propagation`, `semconv/v1.45.0`) | публичный и debug-сервер, цепочка, остановка, API для адаптеров |
| `internal/archtest` | — | граф (см. «Тесты») |

Приватные хелперы — `internal/<что-делает>`, если понадобятся. Тесты используют OTel SDK (`sdk/trace/tracetest`, `sdk/metric` с `ManualReader`) только в `_test.go`: модули SDK есть в `go.mod`, но не в графе пакетов библиотеки; это проверяет `internal/archtest`.

## API

```go
// Config — публичный и debug-сервер. Нулевое значение поля — умолчание,
// его подставляет конструктор; отрицательная длительность — «выключено».
type Config struct {
	Addr              string        `env:"ADDR"`                // New: ":8080", NewDebug: ":8081"
	ReadHeaderTimeout time.Duration `env:"READ_HEADER_TIMEOUT"` // 5s; выключить нельзя (slowloris)
	ReadTimeout       time.Duration `env:"READ_TIMEOUT"`        // 30s
	WriteTimeout      time.Duration `env:"WRITE_TIMEOUT"`       // 60s
	IdleTimeout       time.Duration `env:"IDLE_TIMEOUT"`        // 120s
	MaxHeaderBytes    int           `env:"MAX_HEADER_BYTES"`    // 1 MiB (http.DefaultMaxHeaderBytes)
	// IgnoreRemoteContext — сервис на границе сети: входящему контексту не доверять.
	// false (умолчание) — внутренний сервис, Extract выполняется.
	IgnoreRemoteContext bool `env:"IGNORE_REMOTE_CONTEXT"` // только публичный сервер
	CORS              CORSConfig    `envPrefix:"CORS_"`         // только публичный сервер
}

type CORSConfig struct {
	AllowedOrigins   []string `env:"ALLOWED_ORIGINS"`   // пусто — CORS выключен; "*" — любой источник
	AllowedMethods   []string `env:"ALLOWED_METHODS"`   // сверх GET, HEAD, POST (их браузер разрешает сам)
	AllowedHeaders   []string `env:"ALLOWED_HEADERS"`   // заголовки запроса приложения (Authorization)
	ExposedHeaders   []string `env:"EXPOSED_HEADERS"`   // заголовки ответа приложения
	AllowCredentials bool     `env:"ALLOW_CREDENTIALS"`
}

func (c Config) Validate() error // называет поле Go: "httpserver: ReadHeaderTimeout must not be negative"

type Server struct{ /* … */ }

var (
	_ lifecycle.Component = (*Server)(nil)
	_ lifecycle.Failer    = (*Server)(nil)
)

// New — публичный сервер. Сетевого I/O нет; ошибка — только Validate.
func New(cfg Config, opts ...Option) (*Server, error)

// NewDebug — debug-сервер: /livez, /readyz, /startupz из h, /metrics (если
// metrics != nil), /debug/pprof/. h == nil — паника (ошибка программиста).
func NewDebug(cfg Config, h *health.Health, metrics http.Handler, opts ...Option) (*Server, error)

// Handle регистрирует обработчик на внутреннем http.ServeMux (шаблоны Go 1.22+).
// Сигнатура совпадает с connecthttp.ServeMux. После Start — паника.
func (s *Server) Handle(pattern string, h http.Handler)

func (s *Server) Start(ctx context.Context) error
func (s *Server) Stop(ctx context.Context) error
func (s *Server) Failed() <-chan error
func (s *Server) Drain()             // для lifecycle.OnShutdown; не блокируется
func (s *Server) Addr() net.Addr     // после Start, иначе nil (тесты с ":0")
func (s *Server) Handler() http.Handler // вся цепочка с mux: для httptest

// LongLived снимает с обработчика дедлайны чтения и записи сервера
// (ReadTimeout, WriteTimeout): отдача больших файлов, стримы RPC. Обработчик
// сам следит за ctx и Stopping. Публичный контракт для адаптеров RPC.
func LongLived(h http.Handler) http.Handler

// Stopping закрывается, когда сервер, обслуживающий запрос, начал Stop.
// Долгие обработчики и стримы завершаются по нему, не дожидаясь отмены ctx.
// Без middleware ядра — nil (чтение блокируется навсегда). Публичный контракт для адаптеров RPC.
func Stopping(ctx context.Context) <-chan struct{}

// Outcome — итог запроса для access-log и телеметрии, когда HTTP-статус его не
// отражает (gRPC отвечает 200 и при ошибке). Публичный контракт для адаптеров RPC.
type Outcome struct {
	Status int    // эквивалентный HTTP-статус: уровень access-log, статус спана, error.type при Code == ""
	Code   string // error.type в метрике и спане ("not_found"); пусто — по Status
	Err    error  // причина: только в access-log, клиенту не уходит никогда
	Level  slog.Leveler // уровень access-log; nil — по Status. Пример: Unimplemented — 501, но Warn (ошибка клиента)
}

// RequestID — идентификатор текущего запроса (входящий X-Request-Id или
// созданный ядром). Пусто без middleware ядра. Пропагатор сервиса читает его
// в Inject, чтобы передать дальше.
func RequestID(ctx context.Context) string

// SetOutcome записывает итог текущего запроса. Безопасна при одновременном
// вызове; побеждает последний вызов. Без middleware ядра ничего не делает.
func SetOutcome(ctx context.Context, o Outcome)

type Option func(*options)

func WithLogger(*slog.Logger) Option                      // nil — slog.Default()
func WithTracerProvider(trace.TracerProvider) Option      // nil — глобальный
func WithMeterProvider(metric.MeterProvider) Option       // nil — глобальный
func WithPropagator(propagation.TextMapPropagator) Option // nil — глобальный
func WithMiddleware(mw ...func(http.Handler) http.Handler) Option // проверка подлинности и др.: после платформенных, перед mux
func WithCORSHeaders(allowed, exposed []string) Option   // заголовки протокола от адаптера (connectx.CORSAllowedHeaders())
```

Решения:

- **Один тип `Server` для обоих серверов.** Debug-сервер отличается маршрутами и цепочкой, а не жизненным циклом. К debug-серверу применяется только `WithLogger`; остальные опции он игнорирует (пробы не трассируются и не попадают в access-log) — это в godoc опций.
- **`Handle` на внутреннем mux.** Ядро монтирует несколько обработчиков; тип совпадает с `connecthttp.ServeMux`, поэтому `connecthttp.Mount(srv, cs)` работает без адаптера. Своего 404 нет.
- **`WithCORSHeaders`, а не списки протоколов в ядре.** Ядро не знает заголовков Connect; адаптер отдаёт их функцией, сервис передаёт опцией. Ядро само добавляет только своё: `propagator.Fields()` и `X-Request-Id` в разрешённые, `X-Request-Id` и `X-Trace-Id` в открытые.

### Цепочка middleware публичного сервера

Снаружи внутрь. Каждое звено — неэкспортируемая `func(http.Handler) http.Handler`; порядок фиксирован и покрыт тестом.

**`IgnoreRemoteContext`** (сервис на границе сети) меняет звенья 2, 3 и 6:
- `Extract` не выполняется совсем: ни контекст трассы, ни baggage, ни значения своего пропагатора не попадают в ctx; заголовок фронтенда, которому сервис доверяет, читает его собственное middleware (`WithMiddleware`);
- спан — новый корневой; входящий контекст трассы (разобранный только для ссылки, в ctx не кладётся) — link, если валиден; признак sampled клиента не действует;
- request-id всегда новый; присланный (после той же проверки) пишется в access-log как `client_request_id`;
- `propagator.Fields()` в разрешённые заголовки CORS не добавляются.

1. **state** — кладёт в ctx состояние запроса (итог, `Stopping`), ставит `Connection: close`, если был `Drain`, и сразу определяет маршрут: `mux.Handler(r)` даёт шаблон до входа в цепочку, поэтому имя спана, `http.route` и access-log знают маршрут и у отказов проверки подлинности. Маршрут (`route`) — путь шаблона без метода и хоста: из `"GET api.example.com/files/{id}"` — `/files/{id}`.
2. **telemetry** — `Extract` пропагатора (при `IgnoreRemoteContext` — нет, см. ниже); спан SERVER; `http.route` и имя спана `"{METHOD} {route}"` — только из шаблона маршрута (`r.Pattern` содержит и метод, и хост: они отрезаются), без шаблона — `"{METHOD}"` (кардинальность); `http.server.request.duration` (бакеты semconv 0.005…10 s плюс 30, 60, 120 s), `http.server.active_requests`; атрибуты semconv HTTP v1.45; `error.type` — `Outcome.Code`, иначе статус ≥ 500; статус спана Error при статусе (или `Outcome.Status`) ≥ 500; заголовок ответа `X-Trace-Id` при валидном спане.
3. **request-id** — входящий `X-Request-Id`, если он из печатных ASCII и не длиннее 128 байт, иначе новый (16 случайных байт, hex); в ctx — для `RequestID(ctx)` и через `logx.With(ctx, slog.String("request_id", id))`, в ответ `X-Request-Id`. Обратный путь (значение, извлечённое пропагатором, становится request-id) не нужен: ядро само читает `X-Request-Id`.
4. **access-log** — одна запись после ответа: `method`, `path` (без query), `route`, `status`, `code`, `duration`, `request_size`, `response_size`, `remote_addr`, `user_agent`, `err` (`Outcome.Err`); `trace_id` и `request_id` пишет `logx`. Уровень — `Outcome.Level`, если задан; иначе по `Outcome.Status`, если задан; иначе по статусу ответа: ≥ 500 — Error, ≥ 400 — Warn, иначе Info. Тела и заголовки не пишутся. `path` и `user_agent` длиннее 512 байт обрезаются по границе руны UTF-8 с пометкой `…` (цепочки байтов не UTF-8 заменяются одним U+FFFD и у коротких значений; результат — корректный UTF-8 не длиннее 512 байт) (финальное ревью, [ADR 0002](../../adr/0002-implementation-clarifications.md)).
5. **recover** — паника до отправки заголовков: 500 без тела и без заголовков обработчика (`Set-Cookie`, `Location`, `Cache-Control` и др.; остаются `X-Request-Id`, `X-Trace-Id`, `Access-Control-*`, `Vary`, `Connection`); стек — в лог (Error) отдельной записью; `Outcome.Err`. Паника после отправки заголовков: стек в лог, затем `panic(http.ErrAbortHandler)` — `net/http` рвёт соединение (HTTP/1) или поток (HTTP/2), и клиент не получает обрезанный ответ, похожий на успешный. `http.ErrAbortHandler` от обработчика пробрасывается без записи стека.
6. **cors** — если `AllowedOrigins` не пусто. Preflight (`OPTIONS` с `Access-Control-Request-Method`) отвечается здесь, до проверки подлинности: 204, `Access-Control-Allow-Origin` (точный источник или `*`), `Allow-Methods`, `Allow-Headers`, `Max-Age: 7200`, `Vary: Origin, Access-Control-Request-Method, Access-Control-Request-Headers`; при `AllowCredentials` — `Access-Control-Allow-Credentials: true`. Обычный ответ разрешённому источнику — `Allow-Origin`, `Expose-Headers`, `Vary: Origin`; при `*` в `AllowedOrigins` — без `Vary: Origin`: ответ от источника не зависит ([ADR 0002, пункт 10](../../adr/0002-implementation-clarifications.md)). Чужой источник — без CORS-заголовков (решает браузер).
7. **`WithMiddleware`** в порядке передачи.
8. **mux**.

### Жизненный цикл

- **`Start`**: `net.ListenConfig.Listen(ctx, "tcp", Addr)` — ошибка порта даёт ошибку `Start`; затем `Serve` в горутине и возврат. `http.Server`: `Protocols` HTTP/1 + h2c, таймауты из `Config`, `BaseContext` — ctx сервера со своей отменой (не ctx `Start`), `ErrorLog` — `slog.NewLogLogger` на уровне Warn. Повторный `Start` — `ErrAlreadyStarted`.
- **`Failed`**: `Serve` вернул не `http.ErrServerClosed` до `Stop` — одна неблокирующая отправка; после `Stop` не пишет; канал не закрывается.
- **`Drain`**: флаг; звено state по нему ставит `Connection: close` в каждый ответ. Простаивающие соединения не закрывает — их закрывает `Shutdown` после паузы. Идемпотентен, не блокируется; до `Start` и после `Stop` без эффекта. У debug-сервера не вызывается: пробы работают до конца остановки.
- **`Stop(ctx)`** возвращается не позже дедлайна ctx (контракт `lifecycle.Component`). Пусть `D` — дедлайн, `g = min(1s, (D − сейчас)/2)`:
  1. закрывает канал `Stopping`;
  2. `Shutdown` до `D − g` — мягкая остановка;
  3. не успел — отмена `BaseContext` (обработчики видят `context.Canceled`) и `Shutdown` до `D − g/2`;
  4. не успел — `Close()` и ожидание выхода горутины `Serve` до `D`; ошибка `Stop` содержит `context.DeadlineExceeded` в цепочке.
  Без дедлайна в ctx — шаг 2 до отмены ctx, затем шаги 3–4 без ожидания. Повторный `Stop` и `Stop` без `Start` — `nil`.
- **Таймауты и стримы.** `ReadTimeout`/`WriteTimeout` в HTTP/2 действуют на поток, поэтому `LongLived` снимает их через `http.ResponseController` (`SetReadDeadline`/`SetWriteDeadline` с нулевым временем). Ошибка сброса запрос не прерывает; если запрос прошёл через цепочку сервера, она пишется одной записью Debug в логгер сервера ([ADR 0002](../../adr/0002-implementation-clarifications.md), пункт 17). `WriteTimeout` 60s обрывает ответ дольше минуты: в README — как поднять `WRITE_TIMEOUT` или обернуть обработчик в `LongLived`.

### Debug-сервер

Маршруты: `GET /livez`, `GET /readyz`, `GET /startupz` (`health.*Handler`); `GET /metrics`, если передан; `/debug/pprof/` (`pprof.Index` отдаёт профили по имени, в Go 1.27 и `goroutineleak`), `/debug/pprof/cmdline`, `/profile`, `/symbol`, `/trace`. `profile` и `trace` — `LongLived` (длятся `seconds`). Цепочка — только recover. В `App` он добавляется первым и останавливается последним.

```go
hl := health.New(health.WithLogger(log))
dbg, err := httpserver.NewDebug(cfg.Debug, hl, tel.MetricsHandler(), httpserver.WithLogger(log))
srv, err := httpserver.New(cfg.HTTP, httpserver.WithLogger(log))
srv.Handle("GET /files/{id}", httpserver.LongLived(files))
app := lifecycle.New(
	lifecycle.WithLogger(log),
	lifecycle.OnStarted(hl.MarkStarted),
	lifecycle.OnShutdown(hl.MarkShuttingDown),
	lifecycle.OnShutdown(srv.Drain),
)
app.Add("debug", dbg)
app.Add("http", srv)
```

### Конфиг: умолчания и проверки

| Поле | Умолчание | `Validate` отвергает |
|---|---|---|
| `Addr` | `:8080` / `:8081` | — (ошибку адреса даёт `Start`) |
| `ReadHeaderTimeout` | 5s | < 0 |
| `ReadTimeout`, `WriteTimeout`, `IdleTimeout` | 30s, 60s, 120s | — (< 0 — выключен) |
| `MaxHeaderBytes` | 1 MiB | < 0 |
| `CORS.AllowedOrigins` | пусто (выкл.) | не `scheme://host[:port]` и не `*`; `*` вместе с `AllowCredentials` |
| `CORS.AllowedMethods`, `AllowedHeaders`, `ExposedHeaders` | пусто | пустой элемент; недопустимые для токена HTTP символы |

## Проброс контекста (ADR 0012 шаблона)

| Граница | Где | Действие |
|---|---|---|
| Входящий запрос в любой обработчик (обычный, Connect, gRPC, gRPC-Web, REST-транскодер) | звено telemetry | `Extract` из заголовков |

Пропагатор — `WithPropagator`, без неё `otel.GetTextMapPropagator()`. Исходящих границ нет. Исключение — `IgnoreRemoteContext` (ADR 0012 шаблона, раздел 4): `Extract` не выполняется. Тест: собственный пропагатор кладёт значение из заголовка в ctx; оно видно в обычном обработчике ядра, а в примере — и в сгенерированном обработчике Connect по Connect и по gRPC.

## Рецепты (README) и пример (`examples/`)

- **Без модуля**: `http.Server` с `Protocols`, таймаутами и `lifecycle.Func(start, stop)` — на экран.
- **Connect без адаптера**: в connect-go v2 генератор даёт только `Register<Svc>Handler(*connect.Server, impl)`; монтирование — `connecthttp.Mount(srv, cs)` (`Server.Handle` совпадает с `connecthttp.ServeMux`). Стриминговые процедуры без адаптера обрываются по `ReadTimeout`/`WriteTimeout` (в HTTP/2 — на поток): рецепт это говорит прямо и предлагает адаптер или свой mux-обёртку с `LongLived`. С адаптером — README `go-platform-connect`.
- **REST-пути из `google.api.http`**: транскодер vanguard на под-mux, `srv.Handle("/api/", http.StripPrefix("/api", sub))`: vanguard ставит catch-all `"/"` и ждёт пути без префикса. Цепочка ядра покрывает и его.
- **Отдача файла потоком**: обычный обработчик, `LongLived`, `Content-Disposition`, `Content-Type`, `io.Copy` без буфера в памяти.
- **Границы бакетов**: View SDK (`otelx.WithView`).
- **Сервис на границе сети**: `HTTP_IGNORE_REMOTE_CONTEXT=true`, что меняется, как читать доверенный заголовок фронтенда своим middleware.
- **Request-id дальше по цепочке**: пропагатор, который в `Inject` пишет `httpserver.RequestID(ctx)` в `X-Request-Id`.
- **`WriteTimeout`**: 60s обрывает ответ дольше минуты — поднять `WRITE_TIMEOUT` или `LongLived`.

`examples/` — отдельный модуль `github.com/a1exv1/go-platform-httpserver/examples` (`replace ../`): vanguard находится в alpha и тянет `google.golang.org/grpc` в граф модулей; proto (`testdata/`) и сгенерированный код живут в нём, чтобы connect и protobuf не попали в `go.mod` ядра. Сервис на `core`: унарные процедуры Connect через `connecthttp.Mount` без адаптера (стримов в примере ядра нет), REST через vanguard на `/api/`, отдача файла, debug-сервер. Тест полного цикла — условие выпуска. В `ci.yml` — второй вызов `go-library` с `working-directory: examples`.

## Тесты

Без моков транспорта: `httptest` и настоящий `Server` на `127.0.0.1:0`; клиенты — `http.Client` с HTTP/1.1 и с h2c (`Transport.Protocols` с `SetUnencryptedHTTP2`). Без `time.Sleep`: каналы, `testing/synctest` для логики времени. Тесты ядра — на обычных обработчиках; Connect — только в примере.

- Конфиг: умолчания, `Validate` по каждому полю (имя поля Go в ошибке), отрицательные таймауты.
- `Start` на занятом порту — ошибка; `Failed` при отказе `Serve` и молчание после `Stop`; повторные `Start`/`Stop`.
- **Drain (Go 1.26 и 1.27 в CI):** HTTP/1.1 — `Connection: close`; h2c — клиент получает GOAWAY, активный поток дорабатывает, следующий запрос идёт новым соединением (`httptrace.GotConnInfo.Reused == false`).
- `Stop`: активный запрос дорабатывает; при коротком дедлайне ctx обработчика отменяется, затем соединение закрывается; `Stopping` закрывается в начале.
- `LongLived` переживает `WriteTimeout`; без него ответ обрывается.
- Цепочка: порядок; маршрут известен проверке подлинности и в отказе 401 (`route` в логе); recover (500 до заголовков; обрыв соединения после заголовков; стек в логе; `ErrAbortHandler`); access-log (уровни, `Outcome`, без query, тел и заголовков); request-id (допустимый, недопустимый, новый); `X-Trace-Id`; `SetOutcome` одновременно из горутин (`-race`), последний побеждает, `Err` не в ответе.
- Телеметрия на SDK из тестов: имя спана и `http.route` из шаблона без метода и хоста (`"GET /files/{id}"` → `/files/{id}`), HEAD на GET-шаблон, атрибуты, `error.type`, границы бакетов; `Extract` собственного пропагатора.
- CORS: preflight, чужой источник, `*`, credentials, `WithCORSHeaders`, `propagator.Fields()` (и их отсутствие при `IgnoreRemoteContext`).
- `IgnoreRemoteContext`: значение собственного пропагатора в ctx не появляется; trace_id ответа не совпадает с присланным; sampled клиента не действует; link на входящий спан есть; request-id новый, `client_request_id` в логе. `RequestID(ctx)`: входящий, созданный, пусто без ядра.
- Debug: маршруты, `/readyz` 503 после `MarkShuttingDown`, pprof, `/metrics` есть и нет.
- Горутины: после `Stop` горутин сервера нет.
- **archtest:** граф пакетов корня (без `_test`) — без `connectrpc.com/`, `google.golang.org/protobuf`, `google.golang.org/grpc`, `go.opentelemetry.io/otel/sdk`, `go.opentelemetry.io/contrib`, `prometheus`, `otelx`, других модулей платформы кроме `core`; граф модулей (`go list -m all`) — без `connectrpc.com/`, `google.golang.org/protobuf`, `google.golang.org/grpc`; нет проверяемого пакета — падение.
- **Пример (условие выпуска):** запуск `App` → запросы по Connect, gRPC, HTTP/1.1 JSON и REST → отмена ctx `Run` → `/readyz` 503 → drain → остановка без обрыва активного запроса.
- `Example…` у пакета `httpserver`.

## Требования к сервису и чарту

- `terminationGracePeriodSeconds` — как в README `core` (40s при умолчаниях).
- Порты: публичный 8080, debug 8081; пробы и PodMonitor — на debug-порт.
- `IdleTimeout` сервера должен быть больше таймаута простоя балансировщика в сторону пода: простаивающее соединение первым закрывает балансировщик. Если первым закроет сервер, балансировщик может отправить запрос в закрытое соединение (502). Иначе `IDLE_TIMEOUT` поднимается (или таймаут балансировщика уменьшается). Исправлено при реализации, [ADR 0002](../../adr/0002-implementation-clarifications.md).

## Что ядро обещает адаптеру RPC

Адаптер собирается только на этом API, без доступа к внутренностям:

| Нужда адаптера | API ядра |
|---|---|
| смонтировать процедуры | `Server.Handle` (= `connecthttp.ServeMux`) |
| итог RPC при HTTP 200 | `SetOutcome` |
| стримы без дедлайнов сервера | `LongLived` |
| завершить стримы в начале остановки | `Stopping` |
| атрибуты RPC в спан | `trace.SpanFromContext(ctx)` (спан ядра) |
| заголовки протокола в CORS | `WithCORSHeaders` |

Спецификация адаптера — отдельный документ модуля `go-platform-connect`.

## Что остаётся исполнителю

Внутреннее устройство, приватные типы, тексты логов и ошибок, точный перечень атрибутов semconv.

## Решения автора, а не пользователя

- Умолчания таймаутов (5/30/60/120 s), адреса `:8080`/`:8081`, бакеты до 120 s.
- Имена `X-Request-Id`, `X-Trace-Id`; request-id — hex 16 байт.
- Путь в access-log без query.
- Отмена ctx обработчиков за `min(1s, остаток/2)` до дедлайна `Stop`.
- Debug-сервер без трассировки и access-log.
