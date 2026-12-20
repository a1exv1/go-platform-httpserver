package httpserver

import (
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"

	"github.com/a1exv1/go-platform-core/logx"
)

const (
	requestIDHeader = "X-Request-Id"
	maxRequestIDLen = 128
)

// validRequestID — 1..128 байт, каждый печатный ASCII без пробела (0x21..0x7E).
func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; c < 0x21 || c > 0x7E {
			return false
		}
	}
	return true
}

func newRequestID() string {
	var b [16]byte
	// crypto/rand.Read с Go 1.24 не возвращает ошибку: при отказе падает процесс.
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// requestID — звено request-id: берёт допустимый входящий X-Request-Id или
// создаёт новый, кладёт его в состояние, в логовый контекст и в ответ.
// При IgnoreRemoteContext id всегда новый, а допустимый входящий попадает в
// access-log как client_request_id.
func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(requestIDHeader)
		var clientID string
		if s.cfg.IgnoreRemoteContext && validRequestID(id) {
			clientID = id
			id = ""
		}
		if !validRequestID(id) {
			id = newRequestID()
		}
		w.Header().Set(requestIDHeader, id)
		ctx := r.Context()
		if st := stateFrom(ctx); st != nil {
			st.mu.Lock()
			st.requestID = id
			st.clientRequestID = clientID
			st.mu.Unlock()
		}
		ctx = logx.With(ctx, slog.String("request_id", id))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
