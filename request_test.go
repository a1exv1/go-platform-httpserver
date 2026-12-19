package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestRouteOf(t *testing.T) {
	t.Parallel()

	tests := []struct{ pattern, want string }{
		{"GET /files/{id}", "/files/{id}"},
		{"GET api.local/files/{id}", "/files/{id}"},
		{"/x/", "/x/"},
		{"api.local/", "/"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := routeOf(tt.pattern); got != tt.want {
			t.Errorf("routeOf(%q) = %q, want %q", tt.pattern, got, tt.want)
		}
	}
}

func TestRouteKnownBeforeMiddleware(t *testing.T) {
	t.Parallel()

	var route string
	auth := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route = stateFrom(r.Context()).route
			w.WriteHeader(http.StatusUnauthorized)
		})
	}
	s, err := New(Config{}, quiet, WithMiddleware(auth))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("GET /files/{id}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("handler must not run")
	}))

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/files/7", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}
	if route != "/files/{id}" {
		t.Errorf("route = %q, want /files/{id}", route)
	}
}

func TestSetOutcomeConcurrent(t *testing.T) {
	t.Parallel()

	const n = 50
	var st *requestState
	s, err := New(Config{}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/o", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st = stateFrom(r.Context())
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func(ctx context.Context) {
				defer wg.Done()
				SetOutcome(ctx, Outcome{Code: fmt.Sprint("c", i), Err: errors.New("secret-cause")})
			}(r.Context())
		}
		wg.Wait()
		_, _ = w.Write([]byte("ok"))
	}))

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/o", nil))
	if !strings.HasPrefix(st.outcome.Code, "c") {
		t.Errorf("outcome code = %q, want one of c0..c49", st.outcome.Code)
	}
	if strings.Contains(rec.Body.String(), "secret-cause") || strings.Contains(fmt.Sprint(rec.Header()), "secret-cause") {
		t.Error("Outcome.Err leaked into response")
	}
}

func TestSetOutcomeLastWins(t *testing.T) {
	t.Parallel()

	var st *requestState
	s, err := New(Config{}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/o", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		st = stateFrom(r.Context())
		SetOutcome(r.Context(), Outcome{Code: "first"})
		SetOutcome(r.Context(), Outcome{Code: "second", Status: 404})
	}))
	s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/o", nil))
	if st.outcome.Code != "second" || st.outcome.Status != 404 {
		t.Errorf("outcome = %+v, want second/404", st.outcome)
	}
}

func TestSetOutcomeWithoutServer(t *testing.T) {
	t.Parallel()

	SetOutcome(context.Background(), Outcome{Status: 500}) // не паникует
	if Stopping(context.Background()) != nil {
		t.Error("Stopping without state must be nil")
	}
}

func TestWithMiddlewareNilPanics(t *testing.T) {
	t.Parallel()

	defer func() {
		if recover() == nil {
			t.Error("WithMiddleware(nil) must panic")
		}
	}()
	WithMiddleware(nil)
}

func TestWithMiddlewareOrder(t *testing.T) {
	t.Parallel()

	var got []string
	mk := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = append(got, name)
				if RequestID(r.Context()) == "" {
					t.Errorf("middleware %s: empty RequestID", name)
				}
				next.ServeHTTP(w, r)
			})
		}
	}
	s, err := New(Config{}, quiet, WithMiddleware(mk("a"), mk("b")), WithMiddleware(mk("c")))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got = append(got, "mux") }))
	s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if want := "a b c mux"; strings.Join(got, " ") != want {
		t.Errorf("order = %v, want %s", got, want)
	}
}

func TestRouteEmptyForConnect(t *testing.T) {
	t.Parallel()

	var route string
	mark := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route = stateFrom(r.Context()).route
			next.ServeHTTP(w, r)
		})
	}
	s, err := New(Config{}, quiet, WithMiddleware(mark))
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/a/{id}/", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	req := httptest.NewRequest(http.MethodConnect, "/a/123", nil)
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	if route != "" {
		t.Errorf("CONNECT route = %q, want empty", route)
	}
}
