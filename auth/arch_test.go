package auth_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const module = "github.com/AndreyQuantum/golang-study-ms/auth"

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
		if imp == forbidden || strings.HasPrefix(imp, forbidden+"/") {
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

	storage := []string{
		"database/sql",
		"github.com/jackc/pgx",
		"github.com/pressly/goose",
		module + "/internal/db",
		module + "/migrations",
	}
	transport := []string{
		"google.golang.org/grpc",
		"google.golang.org/protobuf",
		module + "/api",
		module + "/internal/grpcserver",
	}
	repos := []string{module + "/internal/repository/memory", module + "/internal/repository/pg"}
	all := func(groups ...[]string) []string {
		var r []string
		for _, g := range groups {
			r = append(r, g...)
		}
		return r
	}

	t.Run("domain depends on nothing of auth and no infrastructure", func(t *testing.T) {
		for _, imp := range pkgs["/internal/domain"] {
			if strings.HasPrefix(imp, module) {
				t.Errorf("domain импортирует %q", imp)
			}
		}
		requireNoImports(t, pkgs, "/internal/domain", all(storage, transport, []string{"github.com/golang-jwt/jwt", "golang.org/x/crypto"})...)
	})

	t.Run("repositories depend only on domain", func(t *testing.T) {
		for _, pkg := range []string{"/internal/repository/memory", "/internal/repository/pg"} {
			requireNoImports(t, pkgs, pkg, all(transport, []string{
				module + "/internal/service",
				module + "/internal/app",
				module + "/token",
			})...)
		}
	})

	t.Run("service knows no storage and no gRPC", func(t *testing.T) {
		requireNoImports(t, pkgs, "/internal/service", all(storage, transport, repos, []string{module + "/internal/app"})...)
	})

	t.Run("grpc server knows no storage", func(t *testing.T) {
		requireNoImports(t, pkgs, "/internal/grpcserver", all(storage, repos, []string{module + "/internal/app"})...)
	})

	t.Run("public token package is self-contained", func(t *testing.T) {
		requireNoImports(t, pkgs, "/token", all(storage, transport, []string{module + "/internal"})...)
	})

	t.Run("only app wires infrastructure", func(t *testing.T) {
		wired := []string{
			module + "/internal/repository/pg",
			module + "/internal/db",
			module + "/migrations",
			"github.com/pressly/goose",
		}
		for pkg, imports := range pkgs {
			if pkg == "/internal/app" || pkg == "/internal/testdb" {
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
	for _, dir := range []string{"internal/repository/pg", "internal/db", "internal/testdb", "internal/app"} {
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
