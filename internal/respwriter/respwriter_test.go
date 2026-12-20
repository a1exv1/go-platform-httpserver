package respwriter_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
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

// plainWriter — ResponseWriter без Flush, Hijack и ReadFrom.
type plainWriter struct {
	h    http.Header
	body bytes.Buffer
}

func (w *plainWriter) Header() http.Header         { return w.h }
func (w *plainWriter) Write(b []byte) (int, error) { return w.body.Write(b) }
func (w *plainWriter) WriteHeader(int)             {}

func TestWriterFlushError(t *testing.T) {
	t.Parallel()

	w := respwriter.Wrap(&plainWriter{h: http.Header{}})
	if err := http.NewResponseController(w).Flush(); !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("controller Flush err = %v, want ErrNotSupported", err)
	}
	if w.WroteHeader() || w.Status() != 0 {
		t.Errorf("failed Flush marked headers: status=%d wroteHeader=%v", w.Status(), w.WroteHeader())
	}
}

// readerFromWriter — ResponseWriter с ReadFrom, как у net/http.
type readerFromWriter struct {
	*httptest.ResponseRecorder
	called bool
}

func (w *readerFromWriter) ReadFrom(src io.Reader) (int64, error) {
	w.called = true
	return io.Copy(w.ResponseRecorder, src)
}

func TestWriterReadFrom(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		inner    http.ResponseWriter
		delegate bool
	}{
		{name: "inner ReaderFrom", inner: &readerFromWriter{ResponseRecorder: httptest.NewRecorder()}, delegate: true},
		{name: "no ReaderFrom", inner: &plainWriter{h: http.Header{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := respwriter.Wrap(tt.inner)
			rf, ok := any(w).(io.ReaderFrom)
			if !ok {
				t.Fatal("Writer must implement io.ReaderFrom")
			}
			n, err := rf.ReadFrom(strings.NewReader("hello"))
			if err != nil || n != 5 {
				t.Fatalf("ReadFrom = %d, %v; want 5, nil", n, err)
			}
			if w.Written() != 5 || w.Status() != http.StatusOK || !w.WroteHeader() {
				t.Errorf("written=%d status=%d wroteHeader=%v; want 5 200 true", w.Written(), w.Status(), w.WroteHeader())
			}
			if rfw, ok := tt.inner.(*readerFromWriter); ok {
				if !rfw.called || rfw.Body.String() != "hello" {
					t.Errorf("inner ReadFrom called=%v body=%q", rfw.called, rfw.Body.String())
				}
			} else if pw := tt.inner.(*plainWriter); pw.body.String() != "hello" {
				t.Errorf("body = %q, want hello", pw.body.String())
			}
		})
	}
}

// hijackWriter — ResponseWriter, у которого Hijack удаётся.
type hijackWriter struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (w *hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
}

func TestWriterHijackSuccess(t *testing.T) {
	t.Parallel()

	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
	w := respwriter.Wrap(&hijackWriter{ResponseRecorder: httptest.NewRecorder(), conn: c1})
	if _, _, err := w.Hijack(); err != nil {
		t.Fatalf("Hijack: %v", err)
	}
	if w.Status() != http.StatusSwitchingProtocols || !w.WroteHeader() {
		t.Errorf("after Hijack status=%d wroteHeader=%v; want 101 true", w.Status(), w.WroteHeader())
	}
}

// codesWriter — ResponseWriter, который запоминает все вызовы WriteHeader.
type codesWriter struct {
	h     http.Header
	codes []int
}

func (w *codesWriter) Header() http.Header         { return w.h }
func (w *codesWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *codesWriter) WriteHeader(code int)        { w.codes = append(w.codes, code) }
func (w *codesWriter) Flush()                      {}

func (w *codesWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return nil, nil, nil }

// superfluousCall — один вызов обработчика лишнего WriteHeader.
type superfluousCall struct {
	code, sent int
	caller     string
}

// nextLine — «файл:строка» строки, следующей за вызовом nextLine.
func nextLine() string {
	_, file, line, _ := runtime.Caller(1)
	return fmt.Sprintf("%s:%d", filepath.Base(file), line+1)
}

func TestWriterSuperfluousWriteHeader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		do        func(w http.ResponseWriter) string // возвращает ожидаемое место вызова
		noHandler bool                               // OnSuperfluous не задан
		wantCodes []int                              // коды, дошедшие до исходного ResponseWriter
		wantCalls []superfluousCall                  // caller сравнивается с результатом do
	}{
		{
			name: "second WriteHeader not forwarded",
			do: func(w http.ResponseWriter) string {
				w.WriteHeader(http.StatusAccepted)
				at := nextLine()
				w.WriteHeader(http.StatusInternalServerError)
				return at
			},
			wantCodes: []int{http.StatusAccepted},
			wantCalls: []superfluousCall{{code: http.StatusInternalServerError, sent: http.StatusAccepted}},
		},
		{
			name: "after implicit 200",
			do: func(w http.ResponseWriter) string {
				_, _ = w.Write([]byte("x"))
				at := nextLine()
				w.WriteHeader(http.StatusNotFound)
				return at
			},
			wantCodes: []int{},
			wantCalls: []superfluousCall{{code: http.StatusNotFound, sent: http.StatusOK}},
		},
		{
			name: "after Flush",
			do: func(w http.ResponseWriter) string {
				if err := http.NewResponseController(w).Flush(); err != nil {
					panic(err)
				}
				at := nextLine()
				w.WriteHeader(http.StatusNotFound)
				return at
			},
			wantCodes: []int{},
			wantCalls: []superfluousCall{{code: http.StatusNotFound, sent: http.StatusOK}},
		},
		{
			name: "after Hijack",
			do: func(w http.ResponseWriter) string {
				if _, _, err := http.NewResponseController(w).Hijack(); err != nil {
					panic(err)
				}
				at := nextLine()
				w.WriteHeader(http.StatusInternalServerError)
				return at
			},
			wantCodes: []int{},
			wantCalls: []superfluousCall{{code: http.StatusInternalServerError, sent: http.StatusSwitchingProtocols}},
		},
		{
			name: "without OnSuperfluous passed through",
			do: func(w http.ResponseWriter) string {
				w.WriteHeader(http.StatusAccepted)
				w.WriteHeader(http.StatusInternalServerError)
				return ""
			},
			noHandler: true,
			wantCodes: []int{http.StatusAccepted, http.StatusInternalServerError},
		},
		{
			name: "net/http frames skipped",
			do: func(w http.ResponseWriter) string {
				w.WriteHeader(http.StatusAccepted)
				at := nextLine()
				http.Error(w, "boom", http.StatusInternalServerError)
				return at
			},
			wantCodes: []int{http.StatusAccepted},
			wantCalls: []superfluousCall{{code: http.StatusInternalServerError, sent: http.StatusAccepted}},
		},
		{
			name: "informational before final forwarded",
			do: func(w http.ResponseWriter) string {
				w.WriteHeader(http.StatusEarlyHints)
				w.WriteHeader(http.StatusEarlyHints)
				w.WriteHeader(http.StatusCreated)
				return ""
			},
			wantCodes: []int{http.StatusEarlyHints, http.StatusEarlyHints, http.StatusCreated},
		},
		{
			name: "informational after final",
			do: func(w http.ResponseWriter) string {
				w.WriteHeader(http.StatusCreated)
				at := nextLine()
				w.WriteHeader(http.StatusEarlyHints)
				return at
			},
			wantCodes: []int{http.StatusCreated},
			wantCalls: []superfluousCall{{code: http.StatusEarlyHints, sent: http.StatusCreated}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			inner := &codesWriter{h: http.Header{}}
			w := respwriter.Wrap(inner)
			var calls []superfluousCall
			type ctxKey struct{}
			ctx := context.WithValue(context.Background(), ctxKey{}, "req")
			if !tt.noHandler {
				w.OnSuperfluous(ctx, func(got context.Context, code, sent int, caller string) {
					if got.Value(ctxKey{}) != "req" {
						t.Errorf("handler ctx = %v, want the ctx passed to OnSuperfluous", got)
					}
					calls = append(calls, superfluousCall{code: code, sent: sent, caller: caller})
				})
			}
			at := tt.do(w)

			if !slices.Equal(inner.codes, tt.wantCodes) {
				t.Errorf("forwarded codes = %v, want %v", inner.codes, tt.wantCodes)
			}
			if len(calls) != len(tt.wantCalls) {
				t.Fatalf("superfluous calls = %+v, want %d", calls, len(tt.wantCalls))
			}
			for i, c := range calls {
				want := tt.wantCalls[i]
				if c.code != want.code || c.sent != want.sent || !strings.Contains(c.caller, at) {
					t.Errorf("call %d = %+v; want code %d sent %d caller containing %q", i, c, want.code, want.sent, at)
				}
				if strings.Contains(c.caller, "respwriter.go") {
					t.Errorf("caller %q points into respwriter", c.caller)
				}
			}
		})
	}
}
