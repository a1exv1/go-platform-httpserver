package httpserver

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"runtime/pprof"
	"strconv"
	"strings"
	"testing"
	"time"
)

// goroutineLabel — ключ метки pprof, по которой тест находит горутины своего
// сервера среди горутин параллельных тестов.
const goroutineLabel = "httpserver-test"

// startLabeled запускает сервер внутри pprof.Do с меткой теста. Горутины
// наследуют метки создателя, поэтому метку несут горутина Serve и всё, что
// она порождает: горутины соединений HTTP/1, serverConn и readFrames HTTP/2,
// горутины обработчиков потоков.
//
// Предел метода: метку не несут горутины, которые сервер запускает не из
// горутин с меткой. Это обратные вызовы time.AfterFunc (их горутину создаёт
// рантайм таймеров, метки создателя таймера не наследуются) и горутины,
// порождённые из горутины, которая вызывает Stop (здесь это горутина теста).
// Утечку в них тест не заметит; если сервер начнёт запускать горутины так,
// их нужно проверять отдельно.
func startLabeled(t *testing.T, s *Server) string {
	t.Helper()
	pprof.Do(t.Context(), pprof.Labels(goroutineLabel, t.Name()), func(ctx context.Context) {
		if err := s.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
	})
	return "http://" + s.Addr().String()
}

// labeledGoroutines — число горутин с меткой теста по профилю goroutine
// (debug=1: группы «N @ адреса», строка «# labels: {...}»).
func labeledGoroutines(t *testing.T) int {
	t.Helper()
	var buf bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&buf, 1); err != nil {
		t.Fatal(err)
	}
	want := strconv.Quote(goroutineLabel) + ":" + strconv.Quote(t.Name())
	n := 0
	for _, block := range strings.Split(buf.String(), "\n\n") {
		if !strings.Contains(block, want) {
			continue
		}
		// Первый блок начинается строкой «goroutine profile: total N».
		head, _, _ := strings.Cut(block, " @ ")
		head = head[strings.LastIndexByte(head, '\n')+1:]
		k, err := strconv.Atoi(head)
		if err != nil {
			t.Fatalf("goroutine profile: bad group header %q", head)
		}
		n += k
	}
	return n
}

// waitNoServerGoroutines ждёт, пока горутин сервера теста не останется, но не
// дольше 5 s; иначе печатает их стеки.
func waitNoServerGoroutines(t *testing.T) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if labeledGoroutines(t) == 0 {
			return
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			var buf bytes.Buffer
			_ = pprof.Lookup("goroutine").WriteTo(&buf, 1)
			t.Fatalf("server goroutines remain after Stop:\n%s", buf.String())
		}
	}
}

// TestNoGoroutinesAfterStop: после Stop горутин сервера нет (спецификация,
// «Тесты»): HTTP/1 и h2c с открытыми соединениями клиента, после Drain и
// после принудительного Close. Горутины, запущенные time.AfterFunc или из
// горутины, которая вызывает Stop, тест не видит: предел метода описан у
// startLabeled.
func TestNoGoroutinesAfterStop(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		h2c    bool
		drain  bool
		forced bool // обработчик держит запрос, пока Close не закроет соединение
	}{
		{name: "http1", h2c: false},
		{name: "h2c", h2c: true},
		{name: "http1 after drain", h2c: false, drain: true},
		{name: "h2c after drain", h2c: true, drain: true},
		{name: "http1 forced close", h2c: false, forced: true},
		{name: "h2c forced close", h2c: true, forced: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			entered := make(chan struct{})
			// Тело запроса /upload не кончается: клиент держит pw открытым.
			pr, pw := io.Pipe()
			t.Cleanup(func() { _ = pw.Close() })

			s, err := New(testConfig(), quiet)
			if err != nil {
				t.Fatal(err)
			}
			s.Handle("GET /ok", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "ok")
			}))
			// Обработчик не смотрит на ctx и ждёт конца тела: отмена контекста
			// его не завершит, только Close, закрывающий соединение.
			s.Handle("POST /upload", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				close(entered)
				_, _ = io.Copy(io.Discard, r.Body)
			}))
			base := startLabeled(t, s)
			client := newClient(t, tt.h2c)

			// Соединение клиента остаётся открытым (простаивающим) до Stop.
			resp, err := get(t.Context(), client, base+"/ok")
			if err != nil {
				t.Fatalf("GET /ok: %v", err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if n := labeledGoroutines(t); n == 0 {
				t.Fatal("no labeled server goroutines while serving: labels are not inherited")
			}

			uploadDone := make(chan struct{})
			if !tt.forced {
				close(uploadDone)
			} else {
				req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, base+"/upload", pr)
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					defer close(uploadDone)
					if resp, err := client.Do(req); err == nil {
						_ = resp.Body.Close()
					}
				}()
				waitEntered(t, entered)
			}
			if tt.drain {
				s.Drain()
			}

			timeout := 5 * time.Second
			if tt.forced {
				timeout = 200 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			err = s.Stop(ctx)
			switch {
			case tt.forced && err == nil:
				t.Fatal("Stop = nil, want forced close error")
			case !tt.forced && err != nil:
				t.Fatalf("Stop: %v", err)
			}

			// Горутины сервера проверяются, пока тело ещё не кончилось: в
			// случае forced обработчик выходит только потому, что Close
			// закрыл соединение. Клиент HTTP/1 ждёт конца записи тела,
			// поэтому его отпускают уже после проверки.
			waitNoServerGoroutines(t)
			_ = pw.Close()
			<-uploadDone
		})
	}
}
