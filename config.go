package httpserver

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultAddr — адрес публичного сервера.
	defaultAddr = ":8080"
	// defaultDebugAddr — адрес debug-сервера.
	defaultDebugAddr = ":8081"

	defaultReadHeaderTimeout = 5 * time.Second
	defaultReadTimeout       = 30 * time.Second
	defaultWriteTimeout      = 60 * time.Second
	defaultIdleTimeout       = 120 * time.Second
)

// Config — настройки публичного и debug-сервера. Нулевое значение поля —
// умолчание, его подставляет конструктор; отрицательная длительность —
// «выключено».
//
// IdleTimeout — сколько держать простаивающее keep-alive соединение HTTP/1 и
// соединение HTTP/2 без потоков. 0 — умолчание 120s, никогда не ReadTimeout
// (так net/http трактует нулевой http.Server.IdleTimeout). < 0 — таймаута
// простоя нет ни в HTTP/1, ни в HTTP/2: такое соединение закрывают клиент,
// балансировщик или Stop.
type Config struct {
	Addr              string        `env:"ADDR"`                // New: ":8080", NewDebug: ":8081"
	ReadHeaderTimeout time.Duration `env:"READ_HEADER_TIMEOUT"` // 5s; выключить нельзя (slowloris)
	ReadTimeout       time.Duration `env:"READ_TIMEOUT"`        // 30s
	WriteTimeout      time.Duration `env:"WRITE_TIMEOUT"`       // 60s
	IdleTimeout       time.Duration `env:"IDLE_TIMEOUT"`        // 120s; см. выше
	MaxHeaderBytes    int           `env:"MAX_HEADER_BYTES"`    // 1 MiB (http.DefaultMaxHeaderBytes)

	// IgnoreRemoteContext — сервис на границе сети: входящему контексту не доверять.
	// false (умолчание) — внутренний сервис, Extract выполняется.
	IgnoreRemoteContext bool `env:"IGNORE_REMOTE_CONTEXT"` // только публичный сервер

	CORS CORSConfig `envPrefix:"CORS_"` // только публичный сервер
}

// CORSConfig — настройки CORS публичного сервера. Если среди AllowedOrigins
// есть "*", он перекрывает остальные источники.
type CORSConfig struct {
	AllowedOrigins   []string `env:"ALLOWED_ORIGINS"` // пусто — CORS выключен; "*" — любой источник
	AllowedMethods   []string `env:"ALLOWED_METHODS"` // сверх GET, HEAD, POST (их браузер разрешает сам)
	AllowedHeaders   []string `env:"ALLOWED_HEADERS"` // заголовки запроса приложения (Authorization)
	ExposedHeaders   []string `env:"EXPOSED_HEADERS"` // заголовки ответа приложения
	AllowCredentials bool     `env:"ALLOW_CREDENTIALS"`
}

// withDefaults подставляет умолчания вместо нулевых значений. Отрицательные
// длительности (выключено) не трогает. CORS и IgnoreRemoteContext не меняет:
// у них нулевое значение — осмысленное.
func (c Config) withDefaults(addr string) Config {
	if c.Addr == "" {
		c.Addr = addr
	}
	if c.ReadHeaderTimeout == 0 {
		c.ReadHeaderTimeout = defaultReadHeaderTimeout
	}
	if c.ReadTimeout == 0 {
		c.ReadTimeout = defaultReadTimeout
	}
	if c.WriteTimeout == 0 {
		c.WriteTimeout = defaultWriteTimeout
	}
	if c.IdleTimeout == 0 {
		c.IdleTimeout = defaultIdleTimeout
	}
	if c.MaxHeaderBytes == 0 {
		c.MaxHeaderBytes = http.DefaultMaxHeaderBytes
	}
	return c
}

// Validate проверяет конфиг и возвращает все нарушения разом (errors.Join).
// Сообщения называют поле Go: "httpserver: ReadHeaderTimeout must not be negative".
// Ошибку адреса даёт Start, не Validate.
func (c Config) Validate() error {
	var errs []error
	if c.ReadHeaderTimeout < 0 {
		errs = append(errs, errors.New("httpserver: ReadHeaderTimeout must not be negative"))
	}
	if c.MaxHeaderBytes < 0 {
		errs = append(errs, errors.New("httpserver: MaxHeaderBytes must not be negative"))
	}
	return errors.Join(append(errs, c.CORS.validate()...)...)
}

func (c CORSConfig) validate() []error {
	var errs []error
	wildcard := false
	for _, o := range c.AllowedOrigins {
		if o == "*" {
			wildcard = true
			continue
		}
		if !validOrigin(o) {
			errs = append(errs, fmt.Errorf("httpserver: CORS.AllowedOrigins: %q is not scheme://host[:port] or *", o))
		}
	}
	if wildcard && c.AllowCredentials {
		errs = append(errs, errors.New(`httpserver: CORS.AllowCredentials must not be combined with CORS.AllowedOrigins "*"`))
	}
	errs = appendTokenErrs(errs, "CORS.AllowedMethods", c.AllowedMethods)
	errs = appendTokenErrs(errs, "CORS.AllowedHeaders", c.AllowedHeaders)
	errs = appendTokenErrs(errs, "CORS.ExposedHeaders", c.ExposedHeaders)
	return errs
}

func appendTokenErrs(errs []error, field string, vals []string) []error {
	for _, v := range vals {
		if !validToken(v) {
			errs = append(errs, fmt.Errorf("httpserver: %s: %q is not a valid HTTP token", field, v))
		}
	}
	return errs
}

// validOrigin — каноническая форма Origin, которую шлёт браузер:
// scheme://host[:port] строчными буквами, схема http или https, порт 1–65535,
// без пути, query, фрагмента и userinfo. IPv6 — в скобках: http://[::1]:8080.
func validOrigin(s string) bool {
	if s == "" || s != strings.ToLower(s) || strings.Contains(s, "#") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	if (u.Scheme != "http" && u.Scheme != "https") ||
		u.Hostname() == "" || u.OmitHost || u.User != nil ||
		u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	return true
}

// validToken — непустой токен RFC 9110 (tchar).
func validToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		switch {
		case b >= '0' && b <= '9', b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z':
		case strings.IndexByte("!#$%&'*+-.^_`|~", b) >= 0:
		default:
			return false
		}
	}
	return true
}
