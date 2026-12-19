package httpserver

// Drain переводит сервер в режим ухода: HTTP/1 перестаёт держать соединения
// (SetKeepAlivesEnabled(false)), а каждый следующий ответ несёт заголовок
// Connection: close. По нему сервер HTTP/2 шлёт GOAWAY с NO_ERROR и
// дорабатывает начатые потоки, а клиенты открывают новые соединения. Слушатель
// остаётся открытым: балансировщик ещё может прислать новые соединения.
//
// Drain предназначен для lifecycle.OnShutdown. У debug-сервера его не
// вызывают: пробы должны работать до конца остановки. Идемпотентен и не
// блокируется; до Start и после Stop ничего не делает.
func (s *Server) Drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.stopped {
		return
	}
	s.draining.Store(true)
	s.srv.SetKeepAlivesEnabled(false)
}
