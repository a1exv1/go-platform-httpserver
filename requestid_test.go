package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestRequestID(t *testing.T) {
	t.Parallel()

	hex32 := regexp.MustCompile(`^[0-9a-f]{32}$`)
	tests := []struct {
		name    string
		in      string
		wantSet bool // true — вернуть входящий как есть
	}{
		{"valid", "abc-123", true},
		{"max length", strings.Repeat("a", 128), true},
		{"control byte", "a\x01b", false},
		{"space", "a b", false},
		{"non-ascii", "aé", false},
		{"too long", strings.Repeat("a", 129), false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var inCtx string
			s, err := New(Config{}, quiet)
			if err != nil {
				t.Fatal(err)
			}
			s.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				inCtx = RequestID(r.Context())
				_, _ = w.Write([]byte("body"))
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.in != "" {
				req.Header["X-Request-Id"] = []string{tt.in}
			}
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)

			got := rec.Result().Header.Get("X-Request-Id")
			if got != inCtx {
				t.Errorf("header %q != ctx %q", got, inCtx)
			}
			if tt.wantSet {
				if got != tt.in {
					t.Errorf("id = %q, want %q", got, tt.in)
				}
			} else if !hex32.MatchString(got) {
				t.Errorf("id = %q, want 32 hex chars", got)
			}
		})
	}
}

func TestRequestIDWithoutServer(t *testing.T) {
	t.Parallel()

	if got := RequestID(context.Background()); got != "" {
		t.Errorf("RequestID = %q, want empty", got)
	}
}

func TestRequestIDUnique(t *testing.T) {
	t.Parallel()

	if a, b := newRequestID(), newRequestID(); a == b {
		t.Errorf("duplicate ids %q", a)
	}
}
