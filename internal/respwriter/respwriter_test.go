package respwriter_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/a1exv1/go-platform-httpserver/internal/respwriter"
)

func TestWriter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		do          func(w http.ResponseWriter)
		wantStatus  int
		wantWritten int64
		wantHeader  bool
		wantCode    int // статус, который получил исходный ResponseWriter; 0 — не проверять
	}{
		{
			name:       "nothing written",
			do:         func(http.ResponseWriter) {},
			wantStatus: 0, wantWritten: 0, wantHeader: false, wantCode: http.StatusOK,
		},
		{
			name:       "write implies 200",
			do:         func(w http.ResponseWriter) { _, _ = w.Write([]byte("hello")) },
			wantStatus: http.StatusOK, wantWritten: 5, wantHeader: true, wantCode: http.StatusOK,
		},
		{
			name: "explicit status then writes",
			do: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("ab"))
				_, _ = w.Write([]byte("cde"))
			},
			wantStatus: http.StatusNotFound, wantWritten: 5, wantHeader: true, wantCode: http.StatusNotFound,
		},
		{
			name: "second WriteHeader ignored",
			do: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusAccepted)
				w.WriteHeader(http.StatusInternalServerError)
			},
			wantStatus: http.StatusAccepted, wantHeader: true, wantCode: http.StatusAccepted,
		},
		{
			name: "informational status is not final",
			do: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusEarlyHints)
				w.WriteHeader(http.StatusCreated)
			},
			// ResponseRecorder не различает 1xx: проверяем только обёртку.
			wantStatus: http.StatusCreated, wantHeader: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			w := respwriter.Wrap(rec)
			tt.do(w)
			if got := w.Status(); got != tt.wantStatus {
				t.Errorf("Status = %d, want %d", got, tt.wantStatus)
			}
			if got := w.Written(); got != tt.wantWritten {
				t.Errorf("Written = %d, want %d", got, tt.wantWritten)
			}
			if got := w.WroteHeader(); got != tt.wantHeader {
				t.Errorf("WroteHeader = %v, want %v", got, tt.wantHeader)
			}
			if tt.wantCode != 0 && rec.Code != tt.wantCode {
				t.Errorf("recorder code = %d, want %d", rec.Code, tt.wantCode)
			}
		})
	}
}

func TestWriterUnwrapAndController(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	w := respwriter.Wrap(rec)
	if w.Unwrap() != rec {
		t.Fatal("Unwrap must return the wrapped writer")
	}
	if w.Header() == nil {
		t.Fatal("Header must not be nil")
	}
	w.Header().Set("X-A", "1")
	if rec.Header().Get("X-A") != "1" {
		t.Error("Header must be the wrapped writer's header")
	}

	if err := http.NewResponseController(w).Flush(); err != nil {
		t.Fatalf("controller Flush: %v", err)
	}
	if !rec.Flushed {
		t.Error("controller Flush did not reach the recorder")
	}
}

func TestWriterFlusherAndHijacker(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	w := respwriter.Wrap(rec)

	f, ok := any(w).(http.Flusher)
	if !ok {
		t.Fatal("Writer must implement http.Flusher")
	}
	f.Flush()
	if !rec.Flushed {
		t.Error("Flush did not reach the recorder")
	}
	if w.Status() != http.StatusOK || !w.WroteHeader() {
		t.Errorf("after Flush status=%d wroteHeader=%v, want 200 true", w.Status(), w.WroteHeader())
	}

	h, ok := any(w).(http.Hijacker)
	if !ok {
		t.Fatal("Writer must implement http.Hijacker")
	}
	if _, _, err := h.Hijack(); !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("Hijack on recorder err = %v, want ErrNotSupported", err)
	}
}
