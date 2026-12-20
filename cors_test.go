package httpserver

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

const corsOrigin = "https://app.example.com"

// corsServer собирает сервер с CORS и маршрутом GET /x; calls считает вызовы
// обработчика и WithMiddleware.
func corsServer(t *testing.T, cfg Config, opts ...Option) (h http.Handler, calls *int) {
	t.Helper()
	n := 0
	calls = &n
	counter := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n++
			next.ServeHTTP(w, r)
		})
	}
	s, err := New(cfg, append(opts, quiet, WithMiddleware(counter))...)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("GET /x", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { n++ }))
	return s.Handler(), calls
}

func preflight(origin string) *http.Request {
	r := httptest.NewRequest(http.MethodOptions, "/x", http.NoBody)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	r.Header.Set("Access-Control-Request-Method", "POST")
	return r
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

// tokens разбирает список через запятую в нижний регистр.
func tokens(v string) []string {
	var out []string
	for p := range strings.SplitSeq(v, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func hasAll(t *testing.T, name, got string, want ...string) {
	t.Helper()
	have := tokens(got)
	for _, w := range want {
		if !slices.Contains(have, strings.ToLower(w)) {
			t.Errorf("%s = %q, missing %q", name, got, w)
		}
	}
}

func noCORSHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	for k := range rec.Header() {
		if strings.HasPrefix(k, "Access-Control-") {
			t.Errorf("unexpected header %s: %v", k, rec.Header()[k])
		}
	}
}

func TestCORSDisabled(t *testing.T) {
	t.Parallel()

	h, _ := corsServer(t, Config{})
	rec := serve(h, preflight(corsOrigin))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405 from mux", rec.Code)
	}
	noCORSHeaders(t, rec)
	if v := rec.Header().Values("Vary"); len(v) != 0 {
		t.Errorf("Vary = %v, want none", v)
	}
}

func TestCORSPreflightAllowed(t *testing.T) {
	t.Parallel()

	cfg := Config{CORS: CORSConfig{
		AllowedOrigins:   []string{corsOrigin, "http://localhost:3000"},
		AllowedMethods:   []string{"put", "DELETE", "post"},
		AllowedHeaders:   []string{"Authorization", "x-request-id"},
		AllowCredentials: true,
	}}
	h, calls := corsServer(t, cfg, WithPropagator(testPropagator()),
		WithCORSHeaders([]string{"Connect-Protocol-Version"}, []string{"Grpc-Status"}))
	rec := serve(h, preflight(corsOrigin))

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if *calls != 0 {
		t.Errorf("handler/middleware calls = %d, want 0", *calls)
	}
	hd := rec.Header()
	if got := hd.Get("Access-Control-Allow-Origin"); got != corsOrigin {
		t.Errorf("Allow-Origin = %q", got)
	}
	if got := hd.Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Errorf("Allow-Credentials = %q", got)
	}
	if got := hd.Get("Access-Control-Max-Age"); got != "7200" {
		t.Errorf("Max-Age = %q", got)
	}
	if got, want := hd.Get("Access-Control-Allow-Methods"), "GET, HEAD, POST, PUT, DELETE"; got != want {
		t.Errorf("Allow-Methods = %q, want %q", got, want)
	}
	hasAll(t, "Allow-Headers", hd.Get("Access-Control-Allow-Headers"),
		"Connect-Protocol-Version", "traceparent", "tracestate", "X-Tenant", "X-Request-Id", "Authorization")
	if got := strings.Count(strings.ToLower(hd.Get("Access-Control-Allow-Headers")), "x-request-id"); got != 1 {
		t.Errorf("X-Request-Id in Allow-Headers %d times, want 1: %q", got, hd.Get("Access-Control-Allow-Headers"))
	}
	hasAll(t, "Vary", strings.Join(hd.Values("Vary"), ","),
		"Origin", "Access-Control-Request-Method", "Access-Control-Request-Headers")
}

func TestCORSPreflightForeignOrigin(t *testing.T) {
	t.Parallel()

	h, calls := corsServer(t, Config{CORS: CORSConfig{AllowedOrigins: []string{corsOrigin}}})
	rec := serve(h, preflight("https://evil.example.com"))
	noCORSHeaders(t, rec)
	if *calls != 1 || rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("middleware calls = %d, status = %d; want request passed on to mux (405)", *calls, rec.Code)
	}
}

func TestCORSOptionsWithoutRequestMethod(t *testing.T) {
	t.Parallel()

	h, calls := corsServer(t, Config{CORS: CORSConfig{AllowedOrigins: []string{corsOrigin}}})
	r := httptest.NewRequest(http.MethodOptions, "/x", http.NoBody)
	r.Header.Set("Origin", corsOrigin)
	rec := serve(h, r)
	if rec.Code != http.StatusMethodNotAllowed || *calls != 1 {
		t.Errorf("status = %d, middleware calls = %d; want mux 405 after middleware", rec.Code, *calls)
	}
	if got := rec.Header().Get("Access-Control-Allow-Methods"); got != "" {
		t.Errorf("Allow-Methods = %q, want none", got)
	}
}

func TestCORSSimpleRequest(t *testing.T) {
	t.Parallel()

	cfg := Config{CORS: CORSConfig{
		AllowedOrigins: []string{corsOrigin},
		ExposedHeaders: []string{"X-App"},
	}}
	h, _ := corsServer(t, cfg, WithCORSHeaders(nil, []string{"Grpc-Status"}))

	r := httptest.NewRequest(http.MethodGet, "/x", http.NoBody)
	r.Header.Set("Origin", corsOrigin)
	rec := serve(h, r)
	hd := rec.Header()
	if got := hd.Get("Access-Control-Allow-Origin"); got != corsOrigin {
		t.Errorf("Allow-Origin = %q", got)
	}
	hasAll(t, "Expose-Headers", hd.Get("Access-Control-Expose-Headers"), "X-Request-Id", "X-Trace-Id", "Grpc-Status", "X-App")
	if got := hd.Values("Vary"); !slices.Equal(got, []string{"Origin"}) {
		t.Errorf("Vary = %v, want [Origin]", got)
	}
	if got := hd.Get("Access-Control-Allow-Credentials"); got != "" {
		t.Errorf("Allow-Credentials = %q, want none", got)
	}

	// Чужой источник и запрос без Origin — без заголовков CORS.
	r = httptest.NewRequest(http.MethodGet, "/x", http.NoBody)
	r.Header.Set("Origin", "https://evil.example.com")
	rec = serve(h, r)
	noCORSHeaders(t, rec)
	if got := rec.Header().Values("Vary"); !slices.Equal(got, []string{"Origin"}) {
		t.Errorf("foreign Vary = %v, want [Origin]", got)
	}
	noCORSHeaders(t, serve(h, httptest.NewRequest(http.MethodGet, "/x", http.NoBody)))
}

func TestCORSVaryAppends(t *testing.T) {
	t.Parallel()

	s, err := New(Config{CORS: CORSConfig{AllowedOrigins: []string{corsOrigin}}}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("GET /x", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
	}))
	r := httptest.NewRequest(http.MethodGet, "/x", http.NoBody)
	r.Header.Set("Origin", corsOrigin)
	got := strings.Join(serve(s.Handler(), r).Header().Values("Vary"), ",")
	hasAll(t, "Vary", got, "Origin", "Accept-Encoding")
}

func TestCORSWildcardAndCredentials(t *testing.T) {
	t.Parallel()

	h, _ := corsServer(t, Config{CORS: CORSConfig{AllowedOrigins: []string{"*", corsOrigin}}})
	r := httptest.NewRequest(http.MethodGet, "/x", http.NoBody)
	r.Header.Set("Origin", "https://any.example.org")
	rec := serve(h, r)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("wildcard Allow-Origin = %q, want *", got)
	}
	if got := rec.Header().Values("Vary"); len(got) != 0 {
		t.Errorf("wildcard simple Vary = %v, want none", got)
	}
	rec = serve(h, preflight("https://any.example.org"))
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("wildcard preflight = %d %q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}

	h, _ = corsServer(t, Config{CORS: CORSConfig{AllowedOrigins: []string{corsOrigin}, AllowCredentials: true}})
	r = httptest.NewRequest(http.MethodGet, "/x", http.NoBody)
	r.Header.Set("Origin", corsOrigin)
	if got := serve(h, r).Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Errorf("Allow-Credentials = %q, want true", got)
	}
}

func TestCORSIgnoreRemoteContext(t *testing.T) {
	t.Parallel()

	for _, ignore := range []bool{false, true} {
		cfg := Config{IgnoreRemoteContext: ignore, CORS: CORSConfig{AllowedOrigins: []string{corsOrigin}}}
		h, _ := corsServer(t, cfg, WithPropagator(testPropagator()))
		got := serve(h, preflight(corsOrigin)).Header().Get("Access-Control-Allow-Headers")
		have := tokens(got)
		for _, f := range []string{"traceparent", "tracestate", "x-tenant"} {
			if slices.Contains(have, f) == ignore {
				t.Errorf("ignore=%v: %s in Allow-Headers %q", ignore, f, got)
			}
		}
		if !slices.Contains(have, "x-request-id") {
			t.Errorf("ignore=%v: X-Request-Id missing: %q", ignore, got)
		}
	}
}

func TestWithCORSHeadersInvalidToken(t *testing.T) {
	t.Parallel()

	for _, tc := range [][2][]string{{{"bad header"}, nil}, {nil, {""}}, {nil, {"a:b"}}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("WithCORSHeaders(%q, %q): no panic", tc[0], tc[1])
				}
			}()
			WithCORSHeaders(tc[0], tc[1])
		}()
	}
}

// TestChainOrder проверяет порядок звеньев: state, telemetry, request-id,
// access-log, recover, cors, user, mux.
func TestChainOrder(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var order []string
	mark := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, name)
	}
	user := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mark("user")
			next.ServeHTTP(w, r)
		})
	}
	s, err := New(Config{CORS: CORSConfig{AllowedOrigins: []string{corsOrigin}}}, quiet, WithMiddleware(user))
	if err != nil {
		t.Fatal(err)
	}
	s.chainHook = func(name string) {
		if name != "user" {
			mark(name)
		}
	}
	s.Handle("GET /x", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { mark("mux") }))
	serve(s.Handler(), httptest.NewRequest(http.MethodGet, "/x", http.NoBody))

	want := []string{"state", "telemetry", "request-id", "access-log", "recover", "cors", "user", "mux"}
	if !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
}

// TestChainTraceIDInAccessLog: telemetry снаружи access-log, поэтому trace_id
// записи совпадает с X-Trace-Id ответа.
func TestChainTraceIDInAccessLog(t *testing.T) {
	t.Parallel()

	env := newOtelEnv()
	logger, buf := newTestLogger()
	s, err := New(Config{}, append(env.options(), WithLogger(logger))...)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("GET /x", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	rec := serve(s.Handler(), httptest.NewRequest(http.MethodGet, "/x", http.NoBody))

	want := rec.Header().Get("X-Trace-Id")
	if want == "" {
		t.Fatal("no X-Trace-Id")
	}
	if got := buf.accessRecord(t)["trace_id"]; got != want {
		t.Errorf("access-log trace_id = %v, want %q", got, want)
	}
}

// TestCORSMultipleOrigins — несколько заголовков Origin (браузер так не
// шлёт): решает первое значение, как r.Header.Get; Allow-Origin — ровно один
// источник, а не склейка значений.
func TestCORSMultipleOrigins(t *testing.T) {
	t.Parallel()

	const evil = "https://evil.example.com"
	tests := []struct {
		name    string
		origins []string
		want    string // Allow-Origin; пусто — заголовков CORS нет
	}{
		{name: "allowed first", origins: []string{corsOrigin, evil}, want: corsOrigin},
		{name: "foreign first", origins: []string{evil, corsOrigin}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h, _ := corsServer(t, Config{CORS: CORSConfig{AllowedOrigins: []string{corsOrigin}}})
			r := httptest.NewRequest(http.MethodGet, "/x", http.NoBody)
			r.Header["Origin"] = tt.origins
			rec := serve(h, r)
			if tt.want == "" {
				noCORSHeaders(t, rec)
				return
			}
			if got := rec.Header().Values("Access-Control-Allow-Origin"); !slices.Equal(got, []string{tt.want}) {
				t.Errorf("Allow-Origin = %q, want [%q]", got, tt.want)
			}
		})
	}
}

// TestCORSPreflightMethodNotAllowed — preflight с методом вне списка: ответ
// всё равно 204 с политикой (Allow-Methods без запрошенного метода), решает
// браузер; обработчик не вызывается.
func TestCORSPreflightMethodNotAllowed(t *testing.T) {
	t.Parallel()

	h, calls := corsServer(t, Config{CORS: CORSConfig{AllowedOrigins: []string{corsOrigin}}})
	r := preflight(corsOrigin)
	r.Header.Set("Access-Control-Request-Method", http.MethodDelete)
	rec := serve(h, r)

	if rec.Code != http.StatusNoContent || *calls != 0 {
		t.Fatalf("status = %d, calls = %d; want 204 and no handler call", rec.Code, *calls)
	}
	if got, want := rec.Header().Get("Access-Control-Allow-Methods"), "GET, HEAD, POST"; got != want {
		t.Errorf("Allow-Methods = %q, want %q", got, want)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != corsOrigin {
		t.Errorf("Allow-Origin = %q, want %q", got, corsOrigin)
	}
}

// TestCORSOriginNull — Origin "null" (sandbox, file://, редиректы) — чужой
// источник при списке; при "*" — Allow-Origin "*", без эха "null".
func TestCORSOriginNull(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		origins []string
		want    string
	}{
		{name: "list", origins: []string{corsOrigin}},
		{name: "wildcard", origins: []string{"*"}, want: "*"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h, calls := corsServer(t, Config{CORS: CORSConfig{AllowedOrigins: tt.origins}})
			for _, r := range []*http.Request{preflight("null"), httptest.NewRequest(http.MethodGet, "/x", http.NoBody)} {
				r.Header.Set("Origin", "null")
				rec := serve(h, r)
				if tt.want == "" {
					noCORSHeaders(t, rec)
					continue
				}
				if got := rec.Header().Get("Access-Control-Allow-Origin"); got != tt.want {
					t.Errorf("%s: Allow-Origin = %q, want %q", r.Method, got, tt.want)
				}
			}
			// Preflight дошёл до mux (405): вызов middleware; GET — middleware
			// и обработчик.
			if tt.want == "" && *calls != 3 {
				t.Errorf("calls = %d, want 3 (preflight and GET passed on)", *calls)
			}
		})
	}
}
