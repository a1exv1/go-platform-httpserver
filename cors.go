package httpserver

import (
	"net/http"
	"strings"
)

// corsMaxAge — Access-Control-Max-Age ответа на preflight: 2 часа.
const corsMaxAge = "7200"

// corsPolicy — заголовки CORS, вычисленные один раз при сборке цепочки.
type corsPolicy struct {
	origins     map[string]struct{}
	wildcard    bool
	credentials bool
	methods     string
	headers     string
	exposed     string
}

// newCORSPolicy строит политику из конфига и опций. Allow-Headers — заголовки
// протокола (WithCORSHeaders), поля пропагатора (кроме IgnoreRemoteContext),
// X-Request-Id и Config.CORS.AllowedHeaders; Expose-Headers — X-Request-Id,
// X-Trace-Id и заголовки протокола и конфига. Повторы убираются без учёта
// регистра, остаётся первое написание.
func (s *Server) newCORSPolicy() *corsPolicy {
	c := s.cfg.CORS
	p := &corsPolicy{origins: make(map[string]struct{}, len(c.AllowedOrigins)), credentials: c.AllowCredentials}
	for _, o := range c.AllowedOrigins {
		if o == "*" {
			p.wildcard = true
		}
		p.origins[o] = struct{}{}
	}

	methods := []string{http.MethodGet, http.MethodHead, http.MethodPost}
	for _, m := range c.AllowedMethods {
		methods = append(methods, strings.ToUpper(m))
	}
	p.methods = joinUnique(methods, strings.ToUpper)

	headers := append([]string(nil), s.opts.corsAllowed...)
	if !s.cfg.IgnoreRemoteContext {
		headers = append(headers, s.opts.resolvedPropagator().Fields()...)
	}
	headers = append(headers, requestIDHeader)
	headers = append(headers, c.AllowedHeaders...)
	p.headers = joinUnique(headers, strings.ToLower)

	exposed := append([]string{requestIDHeader, traceIDHeader}, s.opts.corsExposed...)
	exposed = append(exposed, c.ExposedHeaders...)
	p.exposed = joinUnique(exposed, strings.ToLower)
	return p
}

// joinUnique склеивает значения через ", ", убирая повторы по ключу norm.
func joinUnique(vals []string, norm func(string) string) string {
	seen := make(map[string]struct{}, len(vals))
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		k := norm(v)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, v)
	}
	return strings.Join(out, ", ")
}

// cors — звено CORS. Выключено (Config.CORS.AllowedOrigins пуст) — звена нет.
// Preflight (OPTIONS с Origin и Access-Control-Request-Method) разрешённого
// источника отвечается здесь: 204 с заголовками политики, дальше цепочка не
// идёт. Обычный запрос разрешённого источника получает Allow-Origin и
// Expose-Headers. Чужой источник проходит дальше без заголовков CORS: решает
// браузер. Vary: Origin добавляется (дописывается) к любому ответу на запрос с
// Origin; при "*" ответ от источника не зависит, и Vary не нужен, кроме
// preflight.
func (s *Server) cors(next http.Handler) http.Handler {
	if len(s.cfg.CORS.AllowedOrigins) == 0 {
		return next
	}
	p := s.newCORSPolicy()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		preflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
		if preflight {
			h.Add("Vary", "Origin")
			h.Add("Vary", "Access-Control-Request-Method")
			h.Add("Vary", "Access-Control-Request-Headers")
		} else if !p.wildcard {
			h.Add("Vary", "Origin")
		}

		allowed := p.wildcard
		if !allowed {
			_, allowed = p.origins[origin]
		}
		if !allowed {
			next.ServeHTTP(w, r)
			return
		}

		if p.wildcard {
			h.Set("Access-Control-Allow-Origin", "*")
		} else {
			h.Set("Access-Control-Allow-Origin", origin)
		}
		if p.credentials {
			h.Set("Access-Control-Allow-Credentials", "true")
		}
		if preflight {
			h.Set("Access-Control-Allow-Methods", p.methods)
			h.Set("Access-Control-Allow-Headers", p.headers)
			h.Set("Access-Control-Max-Age", corsMaxAge)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.Set("Access-Control-Expose-Headers", p.exposed)
		next.ServeHTTP(w, r)
	})
}
