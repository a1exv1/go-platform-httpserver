# go-platform-httpserver

Серверная библиотека платформы `go-platform`: публичный HTTP-сервер (HTTP/1.1 и h2c на одном порту), debug-сервер с пробами, `/metrics` и pprof, общая цепочка middleware и остановка без обрыва запросов в Kubernetes.

Статус: **в разработке**, релизов нет.

Модуль нейтрален к транспорту RPC: он принимает `http.Handler`. Адаптер connect-go — отдельный модуль `go-platform-connect`. Зависит от ядра [go-platform-core](https://github.com/a1exv1/go-platform-core).

## Установка

```sh
go get github.com/a1exv1/go-platform-httpserver@latest
```

Требуется Go 1.26 или новее.

## Документы

- [Спецификация](docs/superpowers/specs/2026-12-20-httpserver-design.md)
- [План v0.1](docs/superpowers/plans/2026-12-20-httpserver-v0.1.md)
- [ADR 0001: проверенный стек](docs/adr/0001-verified-stack.md)
- [Соглашения платформы](https://github.com/a1exv1/go-platform-template/blob/main/docs/platform/conventions.md)

## Лицензия

MIT, см. [LICENSE](LICENSE).
