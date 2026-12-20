package httpserver

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// http2FrameGoAway — тип кадра GOAWAY (RFC 9113, 6.8).
const http2FrameGoAway = 0x7

// goAwayTap — клиентское соединение, которое разбирает заголовки кадров
// HTTP/2 от сервера и сообщает о каждом GOAWAY. Сервер не шлёт преамбулу,
// поэтому поток чтения с первого байта состоит из кадров.
type goAwayTap struct {
	net.Conn

	mu   sync.Mutex
	buf  []byte // необработанный хвост: часть заголовка кадра
	skip int    // сколько байт полезной нагрузки текущего кадра ещё пропустить
	code []byte // начало нагрузки GOAWAY: last-stream-id и код ошибки
	in   bool   // читаем нагрузку GOAWAY

	onGoAway func(code uint32) // вызывается на каждом GOAWAY
}

func (c *goAwayTap) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.scan(p[:n])
	return n, err
}

func (c *goAwayTap) scan(b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(b) > 0 {
		if c.skip > 0 {
			k := min(c.skip, len(b))
			if c.in {
				c.code = append(c.code, b[:min(k, 8-len(c.code))]...)
				if len(c.code) == 8 {
					c.in = false
					code := binary.BigEndian.Uint32(c.code[4:8])
					c.onGoAway(code)
				}
			}
			c.skip -= k
			b = b[k:]
			continue
		}
		need := 9 - len(c.buf)
		k := min(need, len(b))
		c.buf = append(c.buf, b[:k]...)
		b = b[k:]
		if len(c.buf) < 9 {
			return
		}
		length := int(c.buf[0])<<16 | int(c.buf[1])<<8 | int(c.buf[2])
		c.in = c.buf[3] == http2FrameGoAway && length >= 8
		c.code = c.code[:0]
		c.skip = length
		c.buf = c.buf[:0]
	}
}

// h2cTapClient — h2c-клиент, чьи соединения проходят через goAwayTap.
// Канал получает код ошибки первого GOAWAY на любом соединении клиента.
func h2cTapClient(t *testing.T) (*http.Client, <-chan uint32) {
	t.Helper()
	goAway := make(chan uint32, 1)
	var once sync.Once
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	tr := &http.Transport{
		Protocols: &p,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := new(net.Dialer).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &goAwayTap{Conn: conn, onGoAway: func(code uint32) {
				once.Do(func() { goAway <- code })
			}}, nil
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}, goAway
}

type traced struct {
	status int
	reused bool
	err    error
}

// tracedGet выполняет GET и сообщает, пошёл ли запрос по уже открытому
// соединению. Тело ответа читается и закрывается.
func tracedGet(ctx context.Context, c *http.Client, url string) traced {
	var reused bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
	})
	resp, err := get(ctx, c, url)
	if err != nil {
		return traced{err: err}
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return traced{status: resp.StatusCode, reused: reused}
}

// slowServer — сервер с маршрутами /ok (любой метод) и GET /slow; /slow закрывает entered и
// ждёт release. release можно звать много раз; Cleanup зовёт его до Stop,
// чтобы упавший тест не оставил обработчик висеть.
func slowServer(t *testing.T) (s *Server, base string, entered <-chan struct{}, release func()) {
	t.Helper()
	enteredc := make(chan struct{})
	releasec := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(releasec) }) }
	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Handle("/ok", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	s.Handle("GET /slow", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(enteredc)
		<-releasec
		_, _ = io.WriteString(w, "done")
	}))
	base = startServer(t, s)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.Stop(ctx)
	})
	t.Cleanup(release) // Cleanup идут в обратном порядке: release раньше Stop
	return s, base, enteredc, release
}

// waitEntered ждёт входа запроса в /slow, но не дольше 5 s.
func waitEntered(t *testing.T, entered <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-entered:
	case <-timer.C:
		t.Fatal("request did not reach /slow")
	}
}

// refusedDuringStop — ошибки запроса, допустимые во время Stop:
//   - ECONNREFUSED: клиент получил GOAWAY, повторил GET на новом соединении,
//     а слушатель уже закрыт Shutdown;
//   - ECONNRESET: соединение закрыто, пока клиент открывал поток;
//   - REFUSED_STREAM: сервер отверг поток после GOAWAY (тип ошибки http2
//     не экспортирован, поэтому сверяется текст).
func refusedDuringStop(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		strings.Contains(err.Error(), "REFUSED_STREAM")
}

func waitGoAway(t *testing.T, goAway <-chan uint32) uint32 {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case code := <-goAway:
		return code
	case <-timer.C:
		t.Fatal("no GOAWAY from server")
		return 0
	}
}

func TestDrainHTTP1(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		drain bool
		close bool
	}{
		{name: "before drain", drain: false, close: false},
		{name: "after drain", drain: true, close: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s, base, _, _ := slowServer(t)
			if tt.drain {
				s.Drain()
			}
			resp, err := get(t.Context(), newClient(t, false), base+"/ok")
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			// Клиент HTTP/1.1 ставит resp.Close по заголовку Connection: close
			// и удаляет сам заголовок из resp.Header (net/http shouldClose).
			if resp.Close != tt.close {
				t.Errorf("resp.Close = %v, want %v", resp.Close, tt.close)
			}
		})
	}
}

// TestStateSetsConnectionClose проверяет само звено state: Connection: close
// после Drain ставит оно. По этому заголовку HTTP/1 закрывает соединение после
// ответа, а HTTP/2 шлёт GOAWAY.
func TestStateSetsConnectionClose(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		draining bool
		want     string
	}{
		{name: "serving", draining: false, want: ""},
		{name: "draining", draining: true, want: "close"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s, err := New(Config{}, quiet)
			if err != nil {
				t.Fatal(err)
			}
			s.Handle("GET /ok", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			s.draining.Store(tt.draining)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ok", http.NoBody))
			if got := rec.Header().Get("Connection"); got != tt.want {
				t.Errorf("Connection = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDrainH2CGoAway(t *testing.T) {
	t.Parallel()

	s, base, entered, release := slowServer(t)
	client, goAway := h2cTapClient(t)

	ac := make(chan traced, 1)
	go func() { ac <- tracedGet(context.Background(), client, base+"/slow") }()
	waitEntered(t, entered)

	s.Drain()

	// B идёт по тому же соединению, что и висящий A, и получает ответ.
	if b := tracedGet(t.Context(), client, base+"/ok"); b.err != nil || b.status != http.StatusOK || !b.reused {
		t.Fatalf("B = %d reused=%v err=%v; want 200 on the same connection", b.status, b.reused, b.err)
	}
	// GOAWAY приходит, пока A ещё активен: его вызывает Connection: close
	// в ответе B, а не простой соединения.
	if code := waitGoAway(t, goAway); code != 0 {
		t.Errorf("GOAWAY code = %d, want NO_ERROR (0)", code)
	}

	release()
	if a := <-ac; a.err != nil || a.status != http.StatusOK {
		t.Fatalf("A = %d err=%v; want 200", a.status, a.err)
	}

	// После GOAWAY клиент открывает новое соединение.
	if c := tracedGet(t.Context(), client, base+"/ok"); c.err != nil || c.status != http.StatusOK || c.reused {
		t.Fatalf("C = %d reused=%v err=%v; want 200 on a new connection", c.status, c.reused, c.err)
	}
}

func TestDrainDuringStop(t *testing.T) {
	t.Parallel()

	s, base, entered, release := slowServer(t)
	client, _ := h2cTapClient(t)

	ac := make(chan traced, 1)
	go func() { ac <- tracedGet(context.Background(), client, base+"/slow") }()
	waitEntered(t, entered)

	s.Drain()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stopc := make(chan error, 1)
	go func() { stopc <- s.Stop(ctx) }()
	<-s.stopping

	// B гонится с GOAWAY от Drain и Shutdown: допустим ответ 200 или отказ
	// из refusedDuringStop. Важно, что он не ломает активный поток A.
	b := tracedGet(t.Context(), client, base+"/ok")
	t.Logf("B: status=%d reused=%v err=%v", b.status, b.reused, b.err)
	switch {
	case b.err != nil && !refusedDuringStop(b.err):
		t.Errorf("B error = %v, want 200 or a refusal", b.err)
	case b.err == nil && b.status != http.StatusOK:
		t.Errorf("B status = %d, want 200 or a refusal", b.status)
	}

	release()
	if a := <-ac; a.err != nil || a.status != http.StatusOK {
		t.Fatalf("A = %d err=%v; want 200", a.status, a.err)
	}
	if err := <-stopc; err != nil {
		t.Fatalf("Stop = %v, want nil", err)
	}
}

func TestDrainIdempotentAndSafe(t *testing.T) {
	t.Parallel()

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	s.Drain() // до Start: без эффекта
	if s.draining.Load() {
		t.Fatal("Drain before Start set the draining flag")
	}

	startServer(t, s)
	if s.draining.Load() {
		t.Fatal("server started in draining state")
	}
	s.Drain()
	s.Drain()
	if !s.draining.Load() {
		t.Fatal("Drain after Start did not set the draining flag")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	s.Drain() // после Stop: без эффекта и без паники
}

func TestDrainAfterStop(t *testing.T) {
	t.Parallel()

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	s.Drain()
	if s.draining.Load() {
		t.Fatal("Drain after Stop set the draining flag")
	}
}

// TestDrainConcurrentWithStop — гонка Drain и Stop под -race: без паники,
// Stop успешен.
func TestDrainConcurrentWithStop(t *testing.T) {
	t.Parallel()

	s, err := New(testConfig(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	stopc := make(chan error, 1)
	wg.Go(s.Drain)
	wg.Go(func() { stopc <- s.Stop(ctx) })
	wg.Wait()
	if err := <-stopc; err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

// TestDrainIdleHTTP1Reused: простаивающее keep-alive соединение HTTP/1,
// открытое до Drain, после Drain принимает запрос (балансировщик ещё шлёт
// трафик в паузе drain), отвечает 200 с Connection: close и только затем
// закрывается сервером — без сброса. Закрывать такие соединения сразу нельзя:
// POST через прокси без повтора получил бы reset или 502.
func TestDrainIdleHTTP1Reused(t *testing.T) {
	t.Parallel()

	t.Run("transport", func(t *testing.T) {
		t.Parallel()

		s, base, _, _ := slowServer(t)
		client := newClient(t, false)
		if a := tracedGet(t.Context(), client, base+"/ok"); a.err != nil || a.status != http.StatusOK {
			t.Fatalf("A = %d err=%v; want 200", a.status, a.err)
		}

		s.Drain()

		var reused bool
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/ok", strings.NewReader("body"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST after Drain: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !reused || !resp.Close {
			t.Fatalf("B = %d reused=%v close=%v; want 200 on the same connection with Connection: close",
				resp.StatusCode, reused, resp.Close)
		}
	})

	t.Run("raw connection", func(t *testing.T) {
		t.Parallel()

		s, _, _, _ := slowServer(t)
		conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", s.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		// roundTrip шлёт POST и возвращает resp.Close (Connection: close).
		roundTrip := func(name string) bool {
			t.Helper()
			if _, err := io.WriteString(conn, "POST /ok HTTP/1.1\r\nHost: x\r\nContent-Length: 4\r\n\r\nbody"); err != nil {
				t.Fatalf("%s: write: %v", name, err)
			}
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatalf("%s: read response: %v", name, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: status = %d, want 200", name, resp.StatusCode)
			}
			return resp.Close
		}

		if roundTrip("A") {
			t.Fatal("A: Connection: close before Drain")
		}
		s.Drain()
		if !roundTrip("B") {
			t.Fatal("B: want Connection: close after Drain")
		}
		// После ответа с Connection: close сервер закрывает соединение
		// корректно: чтение даёт EOF, а не сброс.
		if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
			t.Fatalf("read after B = %v, want EOF", err)
		}
	})
}

// TestDrainIdleH2CReused: соединение h2c без потоков в паузе drain принимает
// запрос, а GOAWAY приходит после ответа на него.
func TestDrainIdleH2CReused(t *testing.T) {
	t.Parallel()

	s, base, _, _ := slowServer(t)
	client, goAway := h2cTapClient(t)
	if a := tracedGet(t.Context(), client, base+"/ok"); a.err != nil || a.status != http.StatusOK {
		t.Fatalf("A = %d err=%v; want 200", a.status, a.err)
	}

	s.Drain()

	// Транспорт не берёт для нового запроса соединение, получившее GOAWAY:
	// Reused == true значит, что GOAWAY до запроса B не было.
	if b := tracedGet(t.Context(), client, base+"/ok"); b.err != nil || b.status != http.StatusOK || !b.reused {
		t.Fatalf("B = %d reused=%v err=%v; want 200 on the same connection", b.status, b.reused, b.err)
	}
	if code := waitGoAway(t, goAway); code != 0 {
		t.Errorf("GOAWAY code = %d, want NO_ERROR (0)", code)
	}
}
