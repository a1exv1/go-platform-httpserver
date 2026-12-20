// Package archtest проверяет граф зависимостей httpserver: в графе пакетов
// и модулей нет транспорта RPC, SDK телеметрии и других модулей платформы,
// кроме ядра.
package archtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	module     = "github.com/a1exv1/go-platform-httpserver"
	coreModule = "github.com/a1exv1/go-platform-core"
	// platformPrefix — общий префикс модулей платформы.
	platformPrefix = "github.com/a1exv1/go-platform-"
)

// forbiddenPackages — префиксы пакетов, которых нет в графе корня.
var forbiddenPackages = []string{
	"connectrpc.com/",
	"google.golang.org/protobuf",
	"google.golang.org/grpc",
	"go.opentelemetry.io/otel/sdk",
	"go.opentelemetry.io/contrib",
	"github.com/prometheus/",
	"github.com/a1exv1/go-platform-otelx",
}

// forbiddenModules — префиксы модулей, которых нет в go list -m all.
var forbiddenModules = []string{
	"connectrpc.com/",
	"google.golang.org/protobuf",
	"google.golang.org/grpc",
}

type pkg struct {
	ImportPath string
	Deps       []string
}

// goList выполняет go list один раз на все тесты пакета.
var goList = sync.OnceValues(func() (map[string]pkg, error) {
	cmd := exec.Command("go", "list", "-deps", "-json=ImportPath,Deps", module)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w\n%s", err, stderr.String())
	}
	pkgs := map[string]pkg{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p pkg
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode go list: %w", err)
		}
		pkgs[p.ImportPath] = p
	}
	return pkgs, nil
})

// rootPackage возвращает корневой пакет. Если его нет, тест падает:
// иначе переименование молча отключило бы проверки.
func rootPackage(t *testing.T) pkg {
	t.Helper()
	pkgs, err := goList()
	if err != nil {
		t.Fatal(err)
	}
	p, ok := pkgs[module]
	if !ok {
		t.Fatalf("пакет %s не найден: проверки графа не выполнены", module)
	}
	return p
}

func hasPrefix(s string, prefixes []string) (string, bool) {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return p, true
		}
	}
	return "", false
}

func TestRootPackageExists(t *testing.T) {
	t.Parallel()
	rootPackage(t)
}

func TestNoForbiddenPackages(t *testing.T) {
	t.Parallel()
	p := rootPackage(t)
	for _, dep := range p.Deps {
		if prefix, bad := hasPrefix(dep, forbiddenPackages); bad {
			t.Errorf("корень зависит от %s (запрещено %q)", dep, prefix)
		}
		if strings.HasPrefix(dep, platformPrefix) &&
			dep != coreModule && !strings.HasPrefix(dep, coreModule+"/") &&
			dep != module && !strings.HasPrefix(dep, module+"/") {
			t.Errorf("корень зависит от %s: из модулей платформы разрешено только ядро", dep)
		}
	}
}

func TestNoForbiddenModules(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("go", "list", "-m", "all")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -m all: %v\n%s", err, stderr.String())
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		mod, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		if prefix, bad := hasPrefix(mod, forbiddenModules); bad {
			t.Errorf("в графе модулей есть %s (запрещено %q)", mod, prefix)
		}
	}
}

// TestCoreImported: корень использует ядро (health), иначе проверка
// «из платформы только ядро» пуста.
func TestCoreImported(t *testing.T) {
	t.Parallel()
	p := rootPackage(t)
	want := coreModule + "/health"
	if !slices.Contains(p.Deps, want) {
		t.Errorf("корень не зависит от %s", want)
	}
}
