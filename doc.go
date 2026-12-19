// Package httpserver — серверная библиотека платформы: публичный HTTP-сервер
// (HTTP/1.1 и h2c на одном порту), debug-сервер с пробами и pprof, цепочка
// middleware и корректная остановка в Kubernetes.
//
// New создаёт публичный сервер, NewDebug — debug-сервер; оба — компоненты
// lifecycle.App из go-platform-core. Цепочка публичного сервера (снаружи
// внутрь): состояние запроса и маршрут, телеметрия OTel с Extract
// пропагатора, request-id, access-log, recover, CORS, middleware сервиса
// (WithMiddleware), mux. Debug-сервер — только recover.
//
// Пакет нейтрален к транспорту RPC: он принимает http.Handler. Адаптер
// connect-go живёт в отдельном модуле go-platform-connect и пользуется только
// публичным API: Server.Handle, SetOutcome, LongLived, Stopping,
// WithCORSHeaders.
//
// Переменные окружения, требования к чарту и рецепты — в README модуля.
package httpserver
