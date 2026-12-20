package httpserver

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestConfigDefaults(t *testing.T) {
	t.Parallel()

	got := Config{}.withDefaults(defaultAddr)
	if got.Addr != ":8080" {
		t.Errorf("Addr = %q, want :8080", got.Addr)
	}
	if got.ReadHeaderTimeout != 5*time.Second {
		t.Errorf("ReadHeaderTimeout = %v", got.ReadHeaderTimeout)
	}
	if got.ReadTimeout != 30*time.Second {
		t.Errorf("ReadTimeout = %v", got.ReadTimeout)
	}
	if got.WriteTimeout != 60*time.Second {
		t.Errorf("WriteTimeout = %v", got.WriteTimeout)
	}
	if got.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %v", got.IdleTimeout)
	}
	if got.MaxHeaderBytes != 1<<20 {
		t.Errorf("MaxHeaderBytes = %d", got.MaxHeaderBytes)
	}

	if d := (Config{}).withDefaults(defaultDebugAddr); d.Addr != ":8081" {
		t.Errorf("debug Addr = %q, want :8081", d.Addr)
	}
}

func TestConfigDefaultsKeepExplicit(t *testing.T) {
	t.Parallel()

	in := Config{
		Addr:              "127.0.0.1:0",
		ReadHeaderTimeout: time.Second,
		ReadTimeout:       -1,
		WriteTimeout:      -1,
		IdleTimeout:       -1,
		MaxHeaderBytes:    4096,
	}
	got := in.withDefaults(defaultAddr)
	if !reflect.DeepEqual(got, in) {
		t.Errorf("withDefaults changed explicit values: %+v -> %+v", in, got)
	}
}

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     Config
		wantErr string // пусто — ошибки нет
	}{
		{name: "zero", cfg: Config{}},
		{name: "negative ReadHeaderTimeout", cfg: Config{ReadHeaderTimeout: -1}, wantErr: "ReadHeaderTimeout"},
		{name: "negative MaxHeaderBytes", cfg: Config{MaxHeaderBytes: -1}, wantErr: "MaxHeaderBytes"},
		{name: "negative other timeouts ok", cfg: Config{ReadTimeout: -1, WriteTimeout: -1, IdleTimeout: -1}},
		{name: "origin without scheme", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"example.com"}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin with port", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"https://a.example:8443"}})},
		{name: "origin wildcard", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"*"}})},
		{name: "wildcard with credentials", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"*"}, AllowCredentials: true}), wantErr: "CORS.AllowCredentials"},
		{name: "origin with path", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"https://a.example/x"}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin with query", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"https://a.example?x=1"}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin ftp", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"ftp://a.example"}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin empty port", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"https://a.example:"}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin port too big", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"https://a.example:99999"}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin port zero", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"https://a.example:0"}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin empty fragment", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"https://a.example#"}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin uppercase", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"HTTPS://A.example"}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin userinfo", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"https://u@a.example"}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin empty string", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{""}}), wantErr: "CORS.AllowedOrigins"},
		{name: "origin ipv6", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"http://[::1]:8080"}})},
		{name: "credentials without origins", cfg: corsCfg(CORSConfig{AllowCredentials: true})},
		{name: "wildcard plus origin", cfg: corsCfg(CORSConfig{AllowedOrigins: []string{"*", "https://a.example"}})},
		{name: "headers empty element", cfg: corsCfg(CORSConfig{AllowedHeaders: []string{""}}), wantErr: "CORS.AllowedHeaders"},
		{name: "headers bad token", cfg: corsCfg(CORSConfig{AllowedHeaders: []string{"X Bad"}}), wantErr: "CORS.AllowedHeaders"},
		{name: "headers ok", cfg: corsCfg(CORSConfig{AllowedHeaders: []string{"Authorization", "X-Custom_1"}})},
		{name: "exposed bad token", cfg: corsCfg(CORSConfig{ExposedHeaders: []string{"X:Bad"}}), wantErr: "CORS.ExposedHeaders"},
		{name: "methods ok", cfg: corsCfg(CORSConfig{AllowedMethods: []string{"PUT"}})},
		{name: "methods bad token", cfg: corsCfg(CORSConfig{AllowedMethods: []string{"P T"}}), wantErr: "CORS.AllowedMethods"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.cfg.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error with %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %q does not name %q", err, tt.wantErr)
			}
			if !strings.HasPrefix(err.Error(), "httpserver: ") {
				t.Errorf("error %q lacks prefix", err)
			}
		})
	}
}

func TestConfigValidateJoinsAll(t *testing.T) {
	t.Parallel()

	err := Config{
		ReadHeaderTimeout: -1,
		MaxHeaderBytes:    -1,
		CORS:              CORSConfig{AllowedHeaders: []string{"X Bad"}},
	}.Validate()
	if err == nil {
		t.Fatal("Validate() = nil")
	}
	for _, field := range []string{"ReadHeaderTimeout", "MaxHeaderBytes", "CORS.AllowedHeaders"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("error %q does not name %s", err, field)
		}
	}
	for _, line := range strings.Split(err.Error(), "\n") {
		if !strings.HasPrefix(line, "httpserver: ") {
			t.Errorf("line %q lacks prefix", line)
		}
	}
}

func corsCfg(c CORSConfig) Config { return Config{CORS: c} }
