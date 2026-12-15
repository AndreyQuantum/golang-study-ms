package ledger_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const module = "github.com/AndreyQuantum/golang-study-ms/ledger"

type pkgInfo struct {
	ImportPath string
	Imports    []string
}

// listPackages возвращает не-тестовые импорты всех пакетов модуля: направление зависимостей проверяется по ним.
func listPackages(t *testing.T) map[string][]string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go не найден в PATH")
	}
	cmd := exec.Command(goBin, "list", "-json", "./...")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	require.NoError(t, cmd.Run(), stderr.String())

	result := map[string][]string{}
	dec := json.NewDecoder(&out)
	for {
		var p pkgInfo
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else {
			require.NoError(t, err)
		}
		result[strings.TrimPrefix(p.ImportPath, module)] = p.Imports
	}
	require.NotEmpty(t, result)
	return result
}

func hasImport(imports []string, forbidden string) bool {
	for _, imp := range imports {
		if imp == forbidden {
			return true
		}
		// корневой пакет модуля сравнивается только точно: иначе под запрет попали бы все его подпакеты
		if forbidden != module && strings.HasPrefix(imp, forbidden+"/") {
			return true
		}
	}
	return false
}

func requireNoImports(t *testing.T, pkgs map[string][]string, pkg string, forbidden ...string) {
	t.Helper()
	imports, ok := pkgs[pkg]
	require.True(t, ok, "пакет %q не найден", pkg)
	for _, f := range forbidden {
		if hasImport(imports, f) {
			t.Errorf("пакет %q не должен импортировать %q", module+pkg, f)
		}
	}
}

func TestDependencyDirection(t *testing.T) {
	pkgs := listPackages(t)

	infra := []string{
		"database/sql",
		"github.com/jackc/pgx",
		"github.com/redis/go-redis",
		"github.com/pressly/goose",
		"github.com/prometheus/client_golang",
		module + "/internal/db",
		module + "/internal/cache",
		module + "/internal/metrics",
		module + "/migrations",
	}
	repos := []string{module + "/internal/repository/memory", module + "/internal/repository/pg"}
	transport := []string{
		"google.golang.org/grpc",
		"google.golang.org/protobuf",
		module + "/api",
		module + "/internal/grpcserver",
		module + "/internal/grpcconv",
		module + "/ledgerclient",
	}

	t.Run("domain depends on nothing of ledger", func(t *testing.T) {
		for _, imp := range pkgs["/internal/domain"] {
			if strings.HasPrefix(imp, module) {
				t.Errorf("domain импортирует %q", imp)
			}
		}
		requireNoImports(t, pkgs, "/internal/domain", append(append([]string{}, infra...), transport...)...)
	})

	t.Run("repositories depend only on domain", func(t *testing.T) {
		for _, pkg := range []string{"/internal/repository/memory", "/internal/repository/pg"} {
			requireNoImports(t, pkgs, pkg,
				module, // корневой пакет ledger
				module+"/internal/service",
				module+"/internal/app",
				"github.com/AndreyQuantum/golang-study-ms/gateway",
			)
		}
	})

	t.Run("service knows no storage and no gRPC", func(t *testing.T) {
		requireNoImports(t, pkgs, "/internal/service", slices.Concat(infra, repos, transport)...)
	})

	t.Run("public package is only the contract", func(t *testing.T) {
		requireNoImports(t, pkgs, "", slices.Concat(infra, repos, transport, []string{module + "/internal/app"})...)
	})

	t.Run("ledgertest knows no storage and no gRPC", func(t *testing.T) {
		requireNoImports(t, pkgs, "/ledgertest", slices.Concat(infra, []string{module + "/internal/repository/pg"}, transport, []string{module + "/internal/app"})...)
	})

	t.Run("ledgerapp is the only public package that wires infrastructure", func(t *testing.T) {
		requireNoImports(t, pkgs, "/ledgerapp", slices.Concat(repos, transport)...)
		assert.Contains(t, pkgs["/ledgerapp"], module+"/internal/app")
	})

	t.Run("grpc server and converters know no storage", func(t *testing.T) {
		for _, pkg := range []string{"/internal/grpcserver", "/internal/grpcconv"} {
			requireNoImports(t, pkgs, pkg, slices.Concat(infra, repos, []string{module + "/internal/app", module + "/ledgerclient"})...)
		}
	})

	t.Run("public grpc client knows no storage and no server", func(t *testing.T) {
		requireNoImports(t, pkgs, "/ledgerclient", slices.Concat(infra, repos, []string{
			module + "/internal/app", module + "/internal/service", module + "/internal/grpcserver",
		})...)
	})

	t.Run("generated api depends only on protobuf and grpc", func(t *testing.T) {
		for _, imp := range pkgs["/api/ledgerv1"] {
			if strings.HasPrefix(imp, module) {
				t.Errorf("api/ledgerv1 импортирует %q", imp)
			}
		}
		requireNoImports(t, pkgs, "/api/ledgerv1", infra...)
	})

	t.Run("migrations embed only sql files", func(t *testing.T) {
		imports, ok := pkgs["/migrations"]
		require.True(t, ok, "пакет migrations со встроенными миграциями не найден")
		for _, imp := range imports {
			if imp != "embed" {
				t.Errorf("migrations импортирует %q: пакет только встраивает *.sql", imp)
			}
		}
	})

	t.Run("only app wires infrastructure", func(t *testing.T) {
		wired := []string{
			module + "/internal/repository/pg", module + "/internal/db", module + "/internal/cache",
			module + "/internal/metrics", module + "/migrations", "github.com/pressly/goose", "github.com/prometheus/client_golang",
		}
		for pkg, imports := range pkgs {
			if pkg == "/internal/app" || pkg == "/internal/testdb" || pkg == "/internal/metrics" {
				continue // testdb импортирует internal/db и используется только из _test.go
			}
			for _, w := range wired {
				if hasImport(imports, w) {
					t.Errorf("пакет %q не должен импортировать %q: подключать инфраструктуру может только app", module+pkg, w)
				}
			}
		}
	})
}

// contextFreeDBCall находит вызовы database/sql без ctx. Допустимы только ...Context-варианты.
// Query() без аргументов - это url.URL.Query, а не database/sql.
var contextFreeDBCall = regexp.MustCompile(`\.(Query|QueryRow|Exec|Prepare)\([^)]|\.(Begin|Ping)\(`)

func TestContextFreeCallDetector(t *testing.T) {
	bad := []string{"pool.Exec(`TRUNCATE x`)", "tx.Query(q)", "db.QueryRow(q)", "db.Begin()", "db.Prepare(q)", "db.Ping()"}
	for _, src := range bad {
		require.True(t, contextFreeDBCall.MatchString(src), src)
	}
	good := []string{"pool.ExecContext(ctx, q)", "q.QueryContext(ctx, q)", "q.QueryRowContext(ctx, q)", "db.BeginTx(ctx, nil)", "db.PingContext(ctx)", "u.Query()"}
	for _, src := range good {
		require.False(t, contextFreeDBCall.MatchString(src), src)
	}
}

// TestNoNonContextDBCalls: в коде, который ходит в БД, нет вызовов без ctx. _test.go вне области проверки.
func TestNoNonContextDBCalls(t *testing.T) {
	for _, dir := range []string{"internal/repository/pg", "internal/db", "internal/testdb"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		require.NoError(t, err)
		require.NotEmpty(t, files, dir)
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(f)
			require.NoError(t, err)
			for i, line := range strings.Split(string(raw), "\n") {
				if code, _, _ := strings.Cut(line, "//"); contextFreeDBCall.MatchString(code) {
					t.Errorf("%s:%d: вызов БД без ctx: %s", f, i+1, strings.TrimSpace(line))
				}
			}
		}
	}
}

// transitiveDeps возвращает все зависимости пакета (`go list -deps`, пакет задаётся путём относительно модуля: "." или "./ledgerclient").
func transitiveDeps(t *testing.T, pkg string) []string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go не найден в PATH")
	}
	cmd := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", pkg)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	require.NoError(t, cmd.Run(), stderr.String())
	deps := strings.Fields(out.String())
	require.NotEmpty(t, deps)
	return deps
}

// TestPublicContractTransitiveDeps: пакеты, которые импортирует gateway (контракт, клиент, сервис в памяти), не тянут
// транзитивно ни БД, ни Redis, ни goose, ни internal/app, internal/db, internal/cache, репозиторий pg и миграции.
// Прямых импортов мало: фабрики в корневом пакете когда-то тащили все драйверы за собой.
func TestPublicContractTransitiveDeps(t *testing.T) {
	forbidden := []string{
		"database/sql",
		"github.com/jackc/pgx",
		"github.com/redis/",
		"github.com/pressly/goose",
		"github.com/prometheus/",
		module + "/internal/metrics",
		module + "/internal/app",
		module + "/internal/repository/pg",
		module + "/internal/db",
		module + "/internal/cache",
		module + "/migrations",
		module + "/ledgerapp",
	}
	for _, pkg := range []string{".", "./ledgertest", "./ledgerclient", "./api/ledgerv1"} {
		t.Run(pkg, func(t *testing.T) {
			for _, d := range transitiveDeps(t, pkg) {
				for _, f := range forbidden {
					if d == f || strings.HasPrefix(d, strings.TrimSuffix(f, "/")+"/") || (strings.HasSuffix(f, "/") && strings.HasPrefix(d, f)) {
						t.Errorf("%s транзитивно зависит от %s (запрещено %s)", pkg, d, f)
					}
				}
			}
		})
	}
	t.Run("detector sees ledgerapp", func(t *testing.T) {
		// контроль: фабрики действительно тянут драйверы, иначе проверка выше ничего не доказывает
		deps := transitiveDeps(t, "./ledgerapp")
		assert.Contains(t, deps, "database/sql")
		assert.Contains(t, deps, module+"/internal/app")
	})
}
