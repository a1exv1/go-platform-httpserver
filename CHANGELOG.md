# Changelog

Формат — [Keep a Changelog](https://keepachangelog.com/ru/1.1.0/), версии — [SemVer](https://semver.org/lang/ru/).

## [Unreleased]

### Изменено

- Общий CI `go-platform-ci` поднят с `v0.6.0` до `v0.7.0`: общая задача `generate`, настраиваемый срок интеграционных тестов, `.go-arch-lint.yml` в эталоне `.gitignore`. Код модуля и `go.mod` это обновление не затрагивает.
- Общий CI `go-platform-ci` поднят с `v0.7.0` до `v0.8.1`: аннотации замечаний линтера даёт `lint-report`, скачивание инструментов печатает размер и итог, Renovate прибирает `go.sum` вложенных модулей (`gomodTidyAll`).
- Общий CI `go-platform-ci` поднят с `v0.5.0` до `v0.6.0`: линтер проверяет файлы с тегом `integration`, запрещён `http.DefaultServeMux`, `release-check` ждёт конца CI на коммите, итоговая задача `ci-ok` идёт на `ubuntu-slim`. Код модуля и `go.mod` это обновление не затрагивает.
- Проверка уязвимостей по расписанию — ежедневно (было еженедельно), как в соглашениях платформы.
- Renovate читает модуль `examples/` пресетом `go-platform-ci`: локальные обходы из `renovate.json` убраны. Свежесть `examples/gen/` проверяет `generate-check`: генерация запускается из `go:generate`. Временные меры [ADR 0004](docs/adr/0004-examples-module-ci.md) сняты.

### Что сделать руками

Ничего.

## [0.1.1] - 2026-12-20

### Исправлено

- **`LongLived`**: ошибки снятия дедлайнов (`SetReadDeadline`, `SetWriteDeadline`) больше не отбрасываются молча — одна запись Debug `http long-lived deadlines not reset` с полями `read_err`, `write_err` в логгер сервера, если запрос прошёл через цепочку сервера. Запрос по-прежнему обслуживается ([ADR 0002](docs/adr/0002-implementation-clarifications.md), пункт 17).
- **Лишний `WriteHeader`** (после окончательного статуса, `Write`, `Flush` или `Hijack`) больше не передаётся в `net/http`, чьё предупреждение указывало на внутреннюю обёртку, а в HTTP/2 не выводилось вовсе. Вместо него — запись Warn `http: superfluous response.WriteHeader call` с полями `status`, `sent_status` и `caller` (место вызова в коде сервиса, кадры `net/http` пропускаются); у публичного сервера — с `request_id` и `trace_id`, у debug-сервера, где звеньев request-id и telemetry нет, — без них. Информационные 1xx до окончательного статуса передаются как раньше ([ADR 0002](docs/adr/0002-implementation-clarifications.md), пункт 18).
- **Access-log**: `path` и `user_agent` с байтами не UTF-8 (путь `%ff`) писались как есть: обработчик логов заменял каждый такой байт на U+FFFD (3 байта), и поле втрое превышало предел в 512 байт; цепочка байтов продолжения обрезалась до одной пометки `…`. Теперь каждая цепочка таких байтов заменяется одним U+FFFD (и у значений короче предела), и результат — корректный UTF-8 не длиннее 512 байт ([ADR 0002](docs/adr/0002-implementation-clarifications.md), пункт 16).

### Изменено

- `network.protocol.version` вычисляется один раз на запрос.
- Тесты: бенчмарк `BenchmarkChain`, телеметрия паники после заголовков, baggage при `IgnoreRemoteContext`, крайние случаи CORS (несколько `Origin`, метод вне списка в preflight, `Origin: null`), `HEAD` на пробы debug-сервера. Ошибок они не нашли.
- Документация: примечание о `Drain` в плане v0.1, правило `Vary` при `*` в спецификации.

## [0.1.0] - 2026-12-20

Первый выпуск. Требует `github.com/a1exv1/go-platform-core` v0.4.0 и Go 1.26. Решения — [спецификация](docs/superpowers/specs/2026-12-20-httpserver-design.md) и [ADR 0001–0004](docs/adr/).

### Добавлено

- **Публичный сервер** `New(cfg, opts...)`: HTTP/1.1 и h2c на одном порту, таймауты из `Config`, `ErrorLog` `net/http` в slog (Warn).
- **Debug-сервер** `NewDebug(cfg, health, metrics, opts...)`: `GET /livez`, `/readyz`, `/startupz` из `health.Health`, `GET /metrics` (если передан обработчик), `/debug/pprof/` на собственном mux; цепочка — только recover.
- **`Server`** — `lifecycle.Component` и `lifecycle.Failer`, одноразовый:
  - `Handle(pattern, h)` — шаблоны `ServeMux` Go 1.22+, совпадает с `connecthttp.ServeMux`; после `Start` — паника.
  - `Start(ctx)` — ошибка порта возвращается из `Start`; уже отменённый или истёкший ctx — ошибка с `ctx.Err()` без открытия порта; повторный — `ErrAlreadyStarted`.
  - `Stop(ctx)` — возвращается не позже дедлайна: закрывает `Stopping`, `Shutdown`, отмена ctx запросов за `min(1s, остаток/2)` до дедлайна, затем `Close`.
  - `Drain()` — для `lifecycle.OnShutdown`: HTTP/1 `Connection: close`, HTTP/2 GOAWAY `NO_ERROR` с доработкой начатых потоков; слушатель и простаивающие соединения остаются открытыми (запрос балансировщика в паузе drain не получает сброс), их закрывает `Shutdown` в `Stop`.
  - `Failed()`, `Addr()`, `Handler()`.
- **`Config`** и **`CORSConfig`** с тегами `env` без префикса (`ADDR`, `READ_HEADER_TIMEOUT`, `READ_TIMEOUT`, `WRITE_TIMEOUT`, `IDLE_TIMEOUT`, `MAX_HEADER_BYTES`, `IGNORE_REMOTE_CONTEXT`, `CORS_*`). Умолчания в коде: `:8080`/`:8081`, 5s/30s/60s/120s, 1 MiB; отрицательная длительность — выключено; `IdleTimeout` < 0 — без таймаута простоя в HTTP/1 и HTTP/2 (а не `ReadTimeout`, как у `net/http` при нуле). `Config.Validate` называет поле Go и возвращает все нарушения разом.
- **Опции:** `WithLogger`, `WithTracerProvider`, `WithMeterProvider`, `WithPropagator`, `WithMiddleware` (nil-элемент — паника), `WithCORSHeaders`.
- **Цепочка публичного сервера** (порядок покрыт тестом): состояние запроса и маршрут из шаблона; телеметрия на OTel API (`Extract` пропагатора, спан SERVER, `http.server.request.duration` с бакетами до 120 s, `http.server.active_requests`, `X-Trace-Id`); request-id (`X-Request-Id`); access-log (`path` и `user_agent` обрезаются до 512 байт); recover (пустой 500 без заголовков обработчика); CORS; `WithMiddleware`; mux.
- **`IgnoreRemoteContext`** — сервис на границе сети: без `Extract`, новый корневой спан со ссылкой на присланный, новый request-id и `client_request_id` в access-log.
- **API для адаптеров RPC:** `LongLived`, `Stopping`, `SetOutcome` и `Outcome` (`Status`, `Code`, `Err`, `Level`), `RequestID`.
- Примеры `Example`, `ExampleNewDebug`, `ExampleLongLived`, `ExampleSetOutcome`, `Example_service`.
- Модуль `examples/`: сервис на `core` с Connect, gRPC и gRPC-Web через `connecthttp.Mount` без адаптера, REST через vanguard, отдачей файла и debug-сервером; тест полного цикла с drain — условие выпуска.
- `internal/archtest`: в графе пакетов нет Connect, protobuf, gRPC, OTel SDK, `contrib`, Prometheus, `otelx`; в графе модулей — нет Connect, protobuf, gRPC.
- ADR 0001 (проверенный стек), 0002 (уточнения при реализации), 0003 (pprof и `DefaultServeMux`), 0004 (CI модуля `examples/`).
- Инфраструктура: общий CI [go-platform-ci](https://github.com/a1exv1/go-platform-ci) `v0.5.0` (workflows `ci` с двумя модулями и `release`, удалённый Taskfile, `.golangci.local.yml`, пресет Renovate `library`), `LICENSE` (MIT).

### Что сделать руками

Ничего: первый выпуск. Сервису на `httpserver` — `terminationGracePeriodSeconds` 40s при умолчаниях `lifecycle`, пробы и PodMonitor на debug-порт 8081, debug-порт не публиковать наружу, не обслуживать `http.DefaultServeMux` (README, «Безопасность»).

[Unreleased]: https://github.com/a1exv1/go-platform-httpserver/compare/v0.1.1...HEAD
[0.1.1]: https://github.com/a1exv1/go-platform-httpserver/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/a1exv1/go-platform-httpserver/releases/tag/v0.1.0
