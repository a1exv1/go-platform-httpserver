package httpserver

import "errors"

// ErrAlreadyStarted возвращает Start, если сервер уже запускали: Server
// одноразовый, повторный запуск после Stop не поддерживается.
var ErrAlreadyStarted = errors.New("httpserver: already started")
