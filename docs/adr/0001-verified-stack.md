# 0001. Проверенный стек: connect-go v2, экосистема Connect, net/http, OTel

Статус: принято · 2026-12-20

Проверено по первоисточникам на 2026-12-20: `proxy.golang.org` (`@latest`), исходники модулей из кеша модулей (`go.mod`, README, `docs/`, код), документация connectrpc.com, заметки к выпускам Go 1.26 и 1.27, исходники `net/http` Go 1.27.5. Утверждения ниже, кроме помеченных «документация», проверены по коду.

## Версии

| Модуль | Версия | Дата | Статус | `go` в go.mod |
|---|---|---|---|---|
| Go | 1.27.5 (stable), 1.26.12 (oldstable) | — | — | — |
| `connectrpc.com/connect/v2` | v2.2.0 | 2026-12-09 | stable, без ломающих изменений в 2.x | 1.26.0 |
| `connectrpc.com/connect` (v1) | v1.21.1 | 2026-10-14 | поддерживается, только исправления | — |
| `connectrpc.com/grpchealth/v2` | v2.1.0 | 2026-11-12 | stable | 1.26.0 |
| `connectrpc.com/grpcreflect/v2` | v2.0.0 | 2026-10-07 | stable | 1.26.0 |
| `connectrpc.com/otelconnect` | v0.12.1 | 2026-12-10 | v0, поддерживает v1 и v2 в одном модуле | 1.26.0 |
| `connectrpc.com/validate` | v0.9.0 | 2026-10-08 | v0, поддерживает v1 и v2 в одном модуле | 1.26.0 |
| `connectrpc.com/vanguard` | v0.6.0 | 2026-12-03 | **alpha** (README: «not yet stable») | 1.26.0 |
| `connectrpc.com/cors` | v0.1.0 | 2024-01-12 | три функции со списками заголовков, без зависимостей | 1.19 |
| `go.opentelemetry.io/otel` (+`metric`, `trace`, `propagation`, `semconv/v1.45.0`) | v1.48.0 | 2026-12-03 | stable | — |
| `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp` | v0.73.0 | 2026-12-05 | v0 | 1.26.0 |
| `google.golang.org/protobuf` | v1.36.12 | 2026-08-10 | stable | — |
| `buf.build/go/protovalidate` | v1.4.1 | 2026-11-13 | stable | — |

**Расхождение с документацией платформы.** Руководство v2 и README `connect` называют модули экосистемы `connectrpc.com/otelconnect/v2`, `connectrpc.com/validate/v2`, `connectrpc.com/vanguard/v2`. Таких модулей в прокси нет (404). Поддержка v2 выпущена в прежних модулях v0: `otelconnect` v0.12, `validate` v0.9, `vanguard` v0.6. Отдельные `/v2` есть только у `grpchealth` и `grpcreflect`. Соглашения («`otelconnect` ≥ v0.12») с этим согласуются.

## connect-go v2

- **Путь импорта** `connectrpc.com/connect/v2`. Пакеты: `connect` (ядро без `net/http`: `Server`, `Client`, `ServerInterceptor`, `Error`, `Code`, `CallInfo`, `Spec`), `connecthttp` (протоколы Connect, gRPC, gRPC-Web поверх `net/http`), `connectproto` (кодеки), `connectgzip`, `connectinprocess` (транспорт в процессе, для тестов). Зависимости модуля: `google.golang.org/protobuf`, `github.com/coder/websocket`, `github.com/google/go-cmp`.
- **Регистрация.** Сгенерированное `Register<Svc>Handler(*connect.Server, impl)`; `connecthttp.Mount(mux, server, opts...)` вешает на mux шаблон на каждую процедуру (`/pkg.Svc/Method`) и запасной шаблон на сервис (`/pkg.Svc/`). Mux — интерфейс `connecthttp.ServeMux{ Handle(pattern, http.Handler) }`. Bidi-процедуры по HTTP/1.x отвечают 505.
- **Перехватчики.** `type ServerInterceptor func(next ServerFunc) ServerFunc`, `ServerFunc func(ctx, Spec, ServerStream) error`. Перехватчик окружает весь вызов, включая чтение и разбор сообщения; передаются в `connect.NewServer(...)`, выполняются в порядке аргументов (первый — внешний). Готового перехватчика восстановления после паники нет: это несколько строк.
- **Ошибки.** На провод уходит только локально созданный `*connect.Error` (`NewError`, `Errorf`, `WithCause` — локально, `WithDetail` — на провод). Любая другая ошибка уходит кодом без сообщения: `Unknown`, а `context.Canceled`/`DeadlineExceeded` — `Canceled`/`DeadlineExceeded` (`scrubHandlerError` в `connecthttp/error.go`). Ошибка удалённого вызова, возвращённая обработчиком, превращается в `Internal` без сообщения. Детали — `connect.ErrorDetail` через `connectproto.NewErrorDetail`.
- **Заголовки и трейлеры** — `connect.CallInfoForServerContext(ctx)` → `RequestHeader()`, `ResponseHeader()`, `ResponseTrailer()`; поля `Protocol`, `PeerAddr`, `SendStats`/`ReceiveStats` (размеры на проводе). HTTP-подробности — `connecthttp.ServerInfoForContext(ctx)`.
- **GET.** Сервер принимает GET для процедур с `idempotency_level = NO_SIDE_EFFECTS` сам, опция не нужна (`WithHTTPGet` — только клиентская). Кеш-заголовки ставит обработчик; `connecthttp.NewNotModifiedError()` даёт 304.
- **Сжатие.** По умолчанию gzip (`connectgzip`), `WithCompressors`, `WithCompressMinBytes`. Размер после распаковки ограничивается при чтении.
- **Лимиты.** `connecthttp.WithReadMaxBytes` — на сообщение, по коду v2.2.0 по умолчанию **4 МиБ** (`defaultReadMaxBytes`); документация connectrpc.com («по умолчанию без лимита») относится к v1 и устарела. `WithSendMaxBytes` по умолчанию без лимита. Общий размер потока — `http.MaxBytesHandler`, Connect переводит `http.MaxBytesError` в правильный код.
- **Таймаут** из заголовков `Connect-Timeout-Ms`/`Grpc-Timeout` применяется к ctx обработчика; верхней границы со стороны сервера нет.
- **WebSocket** в v2 есть, но выключен (`connecthttp.WithWebSocket()`); после upgrade соединение `Shutdown` не ждёт и не закрывает (документация). В v0.1 модуль его не включает.

### Блокирующий вопрос: простая сигнатура обработчика

**Ответ: да, и это единственный режим v2.** Сгенерированный унарный метод — `Method(ctx context.Context, *Req) (*Resp, error)`, как в grpc-go; `connect.Request`/`connect.Response` в v2 нет, а опция `simple` из v1 генератором v2 отвергается. Генератор — `connectrpc.com/connect/v2/cmd/protoc-gen-connect-go`. Теряется только типизированный доступ к заголовкам и трейлерам: они в `connect.CallInfoForServerContext(ctx)`, поэтому обработчик, которому они нужны, импортирует `connect`. Стримы получают сгенерированные именованные типы (`<Svc><Method>ServerStream`). Переезд с grpc-go: унарные обработчики — перегенерацией и заменой регистрации; ошибки `status.Error` нужно заменить переводом ошибок (это и есть правило «прикладной код не импортирует рантайм RPC»).

## Экосистема Connect

| Пакет | Совместимость с v2 | Решение для модуля |
|---|---|---|
| `grpchealth/v2` | `Register(*connect.Server, Checker)`, `Checker.Check(ctx, *CheckRequest)`; `Watcher` необязателен | зависимость адаптера; `Check` поверх `health.Ready` |
| `grpcreflect/v2` | `Register(*connect.Server, ...Option)` | не зависимость: рецепт в README |
| `otelconnect` v0.12.1 | `NewServerInterceptor(...) (connect.ServerInterceptor, error)`, `WithTracerProvider`, `WithMeterProvider`, `WithPropagator`, `WithTrustRemote`, `WithDurationHistogramOptions`; semconv RPC v1.43, метрика `rpc.server.call.duration` | см. дизайн; модуль требует и `connect` v1 (пакет `otelconnect` импортирует v1, +130 КБ бинаря) и `otel/sdk` в `go.mod` |
| `validate` v0.9.0 | `NewServerInterceptor(...) connect.ServerInterceptor`; тянет `protovalidate` → CEL, ANTLR, `x/exp`, `genproto` | не зависимость: рецепт в README |
| `vanguard` v0.6.0 | `vanguard.Mount(connecthttp.ServeMux, *connect.Server)`; ставит **catch-all `"/"`**, вызовы идут через `Server.Call`, перехватчики сервера срабатывают и для REST | alpha; `go.mod` требует `google.golang.org/grpc` v1.83.2 → только в отдельном модуле примера |
| `cors` v0.1.0 | не зависит от connect; списки заголовков | значения взяты в код модуля (см. ниже), не зависимость |

## net/http (Go 1.26 и 1.27)

- **HTTP/1.1 + h2c на одном порту:** `http.Server.Protocols` с `SetHTTP1(true)`, `SetUnencryptedHTTP2(true)` (с Go 1.24). Клиент h2c — `Transport.Protocols` с `SetUnencryptedHTTP2(true)`; `Upgrade: h2c` не поддерживается.
- **Шаблоны `ServeMux`** с методом и подстановками — с Go 1.22. Go 1.26: редирект на слеш — 307 вместо 301.
- **Go 1.27:** `Server.MaxHeaderValueCount` (по умолчанию `DefaultMaxHeaderValueCount`); приоритеты HTTP/2 по RFC 9218 (`Server.DisableClientPriority`); `httptest.NewTestServer` для `testing/synctest`; `synctest.Sleep`; профиль `goroutineleak` в `net/http/pprof`. В 1.26 этих полей нет: модуль на `go 1.26` их не использует.
- **`SetKeepAlivesEnabled(false)`** закрывает простаивающие HTTP/1 соединения и даёт `Connection: close` в ответах HTTP/1. **В HTTP/2 GOAWAY не шлёт:** в коде `// TODO: Issue 26303: close HTTP/2 conns as soon as they become idle.` ([golang/go#26303](https://github.com/golang/go/issues/26303)); соединение HTTP/2 уходит в GOAWAY только когда становится пустым после закрытия потока (`internal/http2/server.go`, `h1ServerKeepAlivesDisabled`). Соединение с непрерывной нагрузкой GOAWAY так и не получит. Сразу закрывать простаивающие HTTP/1 соединения при остановке тоже вредно: запрос, который балансировщик уже отправил в такое соединение, получает сброс, и прокси без повтора отвечает на POST 502. Поэтому `Drain` его не вызывает (решение финального ревью v0.1, [ADR 0002](0002-implementation-clarifications.md)): только `Connection: close` в ответах, простаивающие соединения закрывает `Shutdown` после паузы drain.
- **Заголовок ответа `Connection: close` в HTTP/2** сервер убирает и начинает мягкую остановку соединения: GOAWAY с `NO_ERROR`, текущие потоки дорабатывают (`rws.conn.startGracefulShutdown()`). Это способ послать GOAWAY до `Shutdown`.
- **`Shutdown(ctx)`** закрывает слушатели, запускает функции `RegisterOnShutdown` (HTTP/2 регистрирует там GOAWAY всем соединениям), затем опрашивает соединения до простоя или до `ctx.Done()`; при дедлайне возвращает `ctx.Err()` и соединения не закрывает. Захваченные (hijacked) соединения не ждёт. **`Close()`** закрывает слушатели и все отслеживаемые соединения.
- **`BaseContext`** — корень ctx всех запросов; его отмена видна обработчикам и стримам.

## OpenTelemetry для HTTP

- `otelhttp` v0.73.0: пакеты импортируют только API OTel (плюс `felixge/httpsnoop`, `go-logr`), но `go.mod` требует `otel/sdk` и `sdk/metric`; semconv HTTP v1.45, метрика `http.server.request.duration` с рекомендованными границами 0.005…10 s, своих границ задать нельзя (только view SDK). Модуль `contrib` по соглашениям разрешён только `otelx`.
- `go.opentelemetry.io/otel/semconv/v1.45.0/httpconv` (модуль `otel`, разрешён всем модулям): `NewServerRequestDuration(meter, ...metric.Float64HistogramOption)` принимает свои `WithExplicitBucketBoundaries`, `NewServerActiveRequests`. Этого достаточно для своего middleware на API без `contrib`.
- **RPC в semconv v1.45.0** (`attribute_group.go`, `rpcconv`): `rpc.system.name`, `rpc.method`, `rpc.status_code` (строка, например `"DEADLINE_EXCEEDED"`) и метрика `rpc.server.call.duration` — **Stable**. `otelconnect` v0.12.1 пишет semconv v1.43 и называет код `rpc.response.status_code`; это имя в v1.45 не определено. Адаптер Connect пишет имена v1.45.

## Точные пути модулей экосистемы для connect-go v2

| Назначение | Путь импорта | Версия |
|---|---|---|
| рантайм | `connectrpc.com/connect/v2`, `.../connecthttp`, `.../connectproto`, `.../connectgzip`, `.../connectinprocess` | v2.2.0 |
| генератор | `connectrpc.com/connect/v2/cmd/protoc-gen-connect-go` | v2.2.0 |
| health | `connectrpc.com/grpchealth/v2` | v2.1.0 |
| reflection | `connectrpc.com/grpcreflect/v2` | v2.0.0 |
| OTel | `connectrpc.com/otelconnect` (без `/v2`) | v0.12.1 |
| protovalidate | `connectrpc.com/validate` (без `/v2`) | v0.9.0 |
| REST | `connectrpc.com/vanguard` (без `/v2`) | v0.6.0 |
| CORS-списки | `connectrpc.com/cors` | v0.1.0 |

## Браузер (`@connectrpc/connect-web`), документация connectrpc.com/docs/cors

- Preflight: `Access-Control-Allow-Methods: GET, POST`; `Access-Control-Allow-Headers: Content-Type, Connect-Protocol-Version, Connect-Timeout-Ms, Grpc-Timeout, X-Grpc-Web, X-User-Agent` плюс заголовки приложения (например `Authorization`); `Access-Control-Max-Age: 7200` (потолок Chrome); `Vary: Origin, Access-Control-Request-Method, Access-Control-Request-Headers`; `Access-Control-Allow-Origin` — точный источник, без `*` в эксплуатации.
- Ответ: `Access-Control-Expose-Headers: Grpc-Status, Grpc-Message, Grpc-Status-Details-Bin` плюс заголовки приложения; трейлеры унарного Connect видны как `Trailer-<имя>`.
- GET (`useHttpGet: true` на клиенте, `NO_SIDE_EFFECTS` в proto) обходится без preflight, только если запрос без своих заголовков.

## Замер графа (ADR 0007 шаблона, п. 3)

Модель: модуль с корневым пакетом (`net/http`, `core/health`, `core/lifecycle`, OTel API) и пакетом адаптера (`connect/v2`, `connecthttp`, `grpchealth/v2`, `otelconnect`). Потребитель A импортирует только корневой пакет, B — оба. Go 1.27.5, `go 1.26`.

| Вариант | `go.mod` потребителя A | `go list -m all` A | бинарь A | бинарь B |
|---|---|---|---|---|
| адаптер — подпакет того же модуля | 9 indirect, ни одного модуля Connect | 22 модуля: +`connect` v1.19.1, `connect/v2`, `grpchealth/v2`, `otelconnect`, `protobuf` v1.36.11, `auto/sdk` | 9 689 490 Б | 16 902 786 Б |
| адаптер — отдельный модуль | те же 9 строк | 16 модулей | 9 689 490 Б | — |

Вывод: потребитель ядра без Connect в обоих вариантах получает одинаковые `go.mod` и бинарь. Разница — в графе модулей: при подпакете версии `connect/v2`, `protobuf`, `otelconnect` из `go.mod` модуля становятся минимальными для потребителя (MVS), и модуль выпускается при каждом обновлении Connect. По критерию ADR 0006 шаблона адаптер выполняет пункты 1–4 (новые внешние модули, типы `connect` в API, выпуски из-за чужих обновлений, заменяемый стек). Кроме того, `otelconnect` в версии v0 не даёт модулю, в котором он лежит, выйти в v1.

**Решение** (сессия `go-platform-template`, 2026-12-20): адаптер — отдельный репозиторий `go-platform-connect`, пакет `connectx`. В графе модулей `go-platform-httpserver` нет `connectrpc.com/...` и `google.golang.org/protobuf`; это проверяет `internal/archtest` по `go list -m all`. Всё, чем адаптер пользуется у ядра, — публичный API ядра.

`otelconnect` линкует `connectrpc.com/connect` v1 (пакет импортирует v1 ради совместимости): +130 КБ к бинарю B.

## Риски, о которых задание не спрашивало

1. **`Drain` через `SetKeepAlivesEnabled` не работает для gRPC и рвёт запросы в простаивающих HTTP/1 соединениях.** Нужен только заголовок `Connection: close` в ответах после начала остановки (см. выше). Проверяется тестами с клиентами HTTP/1 и h2c.
2. **gRPC отвечает HTTP 200 и при ошибке** (код в трейлере `grpc-status`). Метрики, спаны и уровень access-log на уровне HTTP для gRPC всегда «успех», если адаптер не сообщит код RPC ядру.
3. **Таймаут из заголовка клиента не ограничен сверху.** Клиент может держать обработчик сколько угодно; серверного предела в connect-go нет.
4. **`ReadTimeout`/`WriteTimeout` `http.Server` действуют и на стримы** (документация Connect): безопасные умолчания для unary обрывают долгие стримы. Нужна настройка по процедуре или осознанные умолчания.
5. **vanguard ставит catch-all `"/"`.** На одном mux с ним «свой 404» ядра и обычные обработчики должны регистрироваться точнее, чем `"/"`; vanguard стоит монтировать на под-mux.
6. **Документация экосистемы v2 расходится с прокси** (`/v2` модулей нет) — генераторы и шаблон должны брать пути из прокси.
7. **`otelconnect` по умолчанию не доверяет входящему контексту трассировки** (новый корневой спан со ссылкой). При HTTP-спане от middleware ядра RPC-спан становится его дочерним, а доверие решает middleware ядра.
