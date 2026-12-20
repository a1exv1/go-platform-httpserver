# 0004. CI второго модуля `examples/`

Статус: заменено · 2026-12-20. Временные меры сняты переходом на `go-platform-ci` v0.6.0: пресет Renovate читает `examples/`, `generate-check` проверяет `examples/gen/` (генерация — из `go:generate` в `examples/generate.go`), PR `[SECURITY]` поднимает оба `go.mod` одной веткой. Текст ниже — история.

## Контекст

`examples/` — отдельный модуль (`replace ../`), чтобы connect, protobuf, vanguard и gRPC не попали в `go.mod` библиотеки ([спецификация](../superpowers/specs/2026-12-20-httpserver-design.md), «Рецепты и пример»). CI проверяет его вторым вызовом общего workflow `go-library` с `working-directory: examples`. Общий CI `go-platform-ci` v0.5.0 рассчитан на один модуль в корне, и для второго модуля в нём есть три пробела.

## Решения

1. **Версия ci в `examples/Taskfile.yml`.** Пресет Renovate `library` ищет `?ref=` только в корневом `Taskfile.yml` (шаблон `^Taskfile`). Локальный `customManagers` в `renovate.json` находит его и в `examples/Taskfile.yml`; группа `go-platform-ci` поднимает оба `?ref=` вместе с версией workflow одним PR. **Удалить** после перехода на `go-platform-ci` v0.6.0: там шаблон пресета — `(^|/)Taskfile`.
2. **Свежесть сгенерированного кода** `examples/gen/` в CI не проверяется: генерация идёт задачей `generate` через `buf` (плагины — `tool`-директивы `go.mod`), а не через `go:generate`, а задача `generate-check` v0.5.0 запускает только `go generate ./...` и потому изменений не видит. До `go-platform-ci` v0.6.0 после правки `testdata/proto` запускайте `task generate` в `examples/` и коммитьте результат.
3. **PR `[SECURITY]` в корне** поднимает версию в `go.mod` корня, но не в `examples/go.mod`. Модуль примера с `replace ../` может потребовать `go mod tidy`, и job `examples` упадёт на `tidy-check`. До `go-platform-ci` v0.6.0 такой PR дополняют руками: `task tidy` в `examples/`.

4. **Renovate не видел `examples/` вовсе** (найдено 2026-12-20 при подключении Renovate к `go-platform-connect`). `config:recommended` включает `:ignoreModulesAndTests`, а тот кладёт `**/examples/**` в `ignorePaths`; опция не сливается (`mergeable: false`). Поэтому `customManagers` из пункта 1 не срабатывал, а `examples/go.mod` не получал PR `[SECURITY]`. `renovate.json` задаёт `ignorePaths` без `examples/`; `examples/go.mod`, как и `go.mod` библиотеки, обновляется только по уязвимостям. Правка пресета — дело `go-platform-ci`: шаблон `(^|/)Taskfile` в v0.6.0 без неё не поможет.

## Последствия

- После выхода `go-platform-ci` v0.6.0: убрать `customManagers` из `renovate.json` (если пресет больше не игнорирует `examples/` — и `ignorePaths` с правилом для `examples/go.mod`), проверить, что `generate-check` видит `examples/`, и закрыть этот ADR пометкой «заменено».
