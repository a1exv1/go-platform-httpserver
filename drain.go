package httpserver

// Drain переводит сервер в режим ухода. HTTP/1 перестаёт держать соединения
// (SetKeepAlivesEnabled(false)), и каждый следующий ответ несёт заголовок
// Connection: close. В HTTP/2 этот заголовок клиенту не уходит: по нему сервер
// шлёт GOAWAY с NO_ERROR и дорабатывает начатые потоки, а клиент открывает
// новое соединение. Слушатель остаётся открытым: балансировщик ещё может
// прислать новые соединения.
//
// Drain предназначен для lifecycle.OnShutdown. У debug-сервера его не
// вызывают: пробы должны работать до конца остановки, для него Drain — пустая
// операция. Идемпотентен; до Start и
// после Stop ничего не делает. Не ждёт запросов, но может подождать, пока
// идущий Start открывает порт.
func (s *Server) Drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.debug || !s.started || s.stopped {
		return
	}
	s.draining.Store(true)
	s.srv.SetKeepAlivesEnabled(false)
}
