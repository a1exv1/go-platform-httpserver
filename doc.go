// Package httpserver — серверная библиотека платформы: публичный HTTP-сервер
// (HTTP/1.1 и h2c на одном порту), debug-сервер с пробами и pprof, цепочка
// middleware и корректная остановка в Kubernetes.
//
// Пакет нейтрален к транспорту RPC: он принимает http.Handler. Адаптер
// connect-go живёт в отдельном модуле go-platform-connect.
package httpserver
