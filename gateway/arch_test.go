package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	ledgerModule = "github.com/AndreyQuantum/golang-study-ms/ledger"
	authModule   = "github.com/AndreyQuantum/golang-study-ms/auth"
)

// forbiddenImports - префиксы пакетов хранилищ: gateway не ходит в БД и Redis сам.
var forbiddenImports = []string{"database/sql", "github.com/jackc/pgx", "github.com/redis/"}

// allowedAuthImports - публичные пакеты модуля auth: gRPC-контракт и локальная проверка JWT. auth/internal и миграции - нельзя.
var allowedAuthImports = map[string]bool{
	authModule + "/api/authv1": true,
	authModule + "/token":      true,
}

// allowedLedgerImports - публичные пакеты модуля ledger: доменные типы и интерфейс Service (корневой пакет),
// gRPC-контракт и клиент. ledger/internal, миграции и команды - нельзя.
var allowedLedgerImports = map[string]bool{
	ledgerModule:                   true,
	ledgerModule + "/api/ledgerv1": true,
	ledgerModule + "/ledgerclient": true,
	ledgerModule + "/ledgertest":   true, // сервис в памяти для тестов, без драйверов БД
}

// checkGatewayImport - правило зависимостей для одного импорта пакета gateway.
func checkGatewayImport(imp string) error {
	for _, f := range forbiddenImports {
		if strings.HasPrefix(imp, f) {
			return fmt.Errorf("импорт хранилища %s запрещён", imp)
		}
	}
	if strings.HasPrefix(imp, ledgerModule+"/") && !allowedLedgerImports[imp] {
		return fmt.Errorf("%s: из модуля ledger разрешены только %s, %s/api/ledgerv1, %s/ledgerclient и %s/ledgertest", imp, ledgerModule, ledgerModule, ledgerModule, ledgerModule)
	}
	if (imp == authModule || strings.HasPrefix(imp, authModule+"/")) && !allowedAuthImports[imp] {
		return fmt.Errorf("%s: из модуля auth разрешены только %s/api/authv1 и %s/token", imp, authModule, authModule)
	}
	return nil
}

func TestCheckGatewayImport(t *testing.T) {
	tests := []struct {
		imp     string
		allowed bool
	}{
		{"net/http", true},
		{"github.com/go-chi/chi/v5", true},
		{"google.golang.org/grpc", true},
		{"github.com/AndreyQuantum/golang-study-ms/ledger", true},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/api/ledgerv1", true},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerclient", true},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/ledgertest", true},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerapp", false},
		{"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1", true},
		{"github.com/AndreyQuantum/golang-study-ms/auth/token", true},
		{"github.com/AndreyQuantum/golang-study-ms/gateway/api", true},
		{"database/sql", false},
		{"github.com/jackc/pgx/v5", false},
		{"github.com/jackc/pgx/v5/pgxpool", false},
		{"github.com/redis/go-redis/v9", false},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service", false},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/migrations", false},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/internal/grpcserver", false},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/internal/grpcconv", false},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/cmd/healthcheck", false},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/api", false},
		{"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerclientx", false},
		{"github.com/AndreyQuantum/golang-study-ms/auth", false},
		{"github.com/AndreyQuantum/golang-study-ms/auth/internal/service", false},
		{"github.com/AndreyQuantum/golang-study-ms/auth/migrations", false},
		{"github.com/AndreyQuantum/golang-study-ms/auth/api/authv1/sub", false},
		{"github.com/AndreyQuantum/golang-study-ms/auth/tokenx", false},
	}
	for _, tt := range tests {
		t.Run(tt.imp, func(t *testing.T) {
			err := checkGatewayImport(tt.imp)
			if tt.allowed {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// depsForbiddenForProduction - то, чего нет в транзитивных зависимостях боевого кода gateway: драйверы и клиенты
// хранилищ, goose, а также внутренности ledger, которые к ним ведут (app, db, cache, репозитории, миграции, фабрики ledgerapp).
var depsForbiddenForProduction = []string{
	"database/sql",
	"github.com/jackc/pgx",
	"github.com/redis/",
	"github.com/pressly/goose",
	ledgerModule + "/internal/app",
	ledgerModule + "/internal/repository",
	ledgerModule + "/internal/db",
	ledgerModule + "/internal/cache",
	ledgerModule + "/migrations",
	ledgerModule + "/ledgerapp",
}

// depsForbiddenForTests - то же для зависимостей вместе с тестами. Исключение одно: репозиторий в памяти
// (ledger/internal/repository/memory), на нём построен ledgertest.NewInMemory; драйверов БД он не тянет.
var depsForbiddenForTests = []string{
	"database/sql",
	"github.com/jackc/pgx",
	"github.com/redis/",
	"github.com/pressly/goose",
	ledgerModule + "/internal/app",
	ledgerModule + "/internal/repository/pg",
	ledgerModule + "/internal/repository/repotest",
	ledgerModule + "/internal/db",
	ledgerModule + "/internal/cache",
	ledgerModule + "/internal/testdb",
	ledgerModule + "/migrations",
	ledgerModule + "/ledgerapp",
}

// forbiddenDep возвращает запрещённый префикс, под который попадает пакет, или "".
func forbiddenDep(pkg string, forbidden []string) string {
	for _, f := range forbidden {
		if pkg == f || strings.HasPrefix(pkg, strings.TrimSuffix(f, "/")+"/") || (strings.HasSuffix(f, "/") && strings.HasPrefix(pkg, f)) {
			return f
		}
	}
	return ""
}

func TestForbiddenDep(t *testing.T) {
	tests := []struct {
		pkg, want string
	}{
		{"database/sql", "database/sql"},
		{"database/sql/driver", "database/sql"},
		{"github.com/jackc/pgx/v5/pgxpool", "github.com/jackc/pgx"},
		{"github.com/redis/go-redis/v9", "github.com/redis/"},
		{"github.com/pressly/goose/v3", "github.com/pressly/goose"},
		{ledgerModule + "/internal/app", ledgerModule + "/internal/app"},
		{ledgerModule + "/internal/repository/pg", ledgerModule + "/internal/repository"},
		{ledgerModule + "/ledgerapp", ledgerModule + "/ledgerapp"},
		{"net/http", ""},
		{ledgerModule, ""},
		{ledgerModule + "/internal/service", ""},
		{ledgerModule + "/ledgerappx", ""},
	}
	for _, tt := range tests {
		t.Run(tt.pkg, func(t *testing.T) {
			assert.Equal(t, tt.want, forbiddenDep(tt.pkg, depsForbiddenForProduction))
		})
	}
	assert.Empty(t, forbiddenDep(ledgerModule+"/internal/repository/memory", depsForbiddenForTests), "memory разрешён тестам")
	assert.NotEmpty(t, forbiddenDep(ledgerModule+"/internal/repository/pg", depsForbiddenForTests))
}

// goListDeps возвращает все (транзитивные) зависимости пакетов gateway: `go list -deps [-test] ./...`.
// Тестовые варианты пакетов ("pkg [pkg.test]") приводятся к обычным именам.
func goListDeps(t *testing.T, withTests bool) []string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go не найден в PATH")
	}
	args := []string{"list", "-deps"}
	if withTests {
		args = append(args, "-test")
	}
	args = append(args, "-f", "{{.ImportPath}}", "./...")
	cmd := exec.Command(goBin, args...)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	require.NoError(t, cmd.Run(), stderr.String())

	set := map[string]bool{}
	for _, line := range strings.Split(out.String(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pkg, _, _ := strings.Cut(line, " [")
		set[pkg] = true
	}
	require.NotEmpty(t, set)
	return slices.Sorted(maps.Keys(set))
}

// TestGatewayTransitiveDeps: в `go list -deps` gateway нет БД, Redis, goose и внутренностей ledger, которые к ним ведут.
// Прямых импортов мало: ledger раньше тянул database/sql и pgx через свой корневой пакет.
func TestGatewayTransitiveDeps(t *testing.T) {
	for _, tt := range []struct {
		name      string
		withTests bool
		forbidden []string
	}{
		{"production code", false, depsForbiddenForProduction},
		{"including tests", true, depsForbiddenForTests},
	} {
		t.Run(tt.name, func(t *testing.T) {
			deps := goListDeps(t, tt.withTests)
			require.Contains(t, deps, ledgerModule, "gateway должен зависеть от контракта ledger")
			for _, d := range deps {
				if f := forbiddenDep(d, tt.forbidden); f != "" {
					t.Errorf("gateway транзитивно зависит от %s (запрещено %s)", d, f)
				}
			}
		})
	}
}

// Gateway знает только публичные пакеты ledger (корневой, ledgerv1, ledgerclient и ledgertest в тестах) и auth (authv1, token):
// ни БД, ни Redis, ни internal-пакетов. Проверяются прямые импорты, транзитивные - в TestGatewayTransitiveDeps.
func TestGatewayDependsOnlyOnLedgerPublicAPI(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go не найден в PATH")
	}
	cmd := exec.Command(goBin, "list", "-json", "./...")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	require.NoError(t, cmd.Run(), stderr.String())

	dec := json.NewDecoder(&out)
	seen := 0
	for {
		var p struct {
			ImportPath   string
			Imports      []string
			TestImports  []string
			XTestImports []string
		}
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else {
			require.NoError(t, err)
		}
		seen++
		// тесты тоже: им нужны только публичные пакеты (authv1 - для fake-клиента, token - для выпуска токенов)
		for _, imp := range slices.Concat(p.Imports, p.TestImports, p.XTestImports) {
			if err := checkGatewayImport(imp); err != nil {
				t.Errorf("%s: %v", p.ImportPath, err)
			}
		}
	}
	require.Positive(t, seen)
}
