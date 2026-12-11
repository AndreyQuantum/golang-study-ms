package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"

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
}

// checkGatewayImport - правило зависимостей для одного импорта пакета gateway.
func checkGatewayImport(imp string) error {
	for _, f := range forbiddenImports {
		if strings.HasPrefix(imp, f) {
			return fmt.Errorf("импорт хранилища %s запрещён", imp)
		}
	}
	if strings.HasPrefix(imp, ledgerModule+"/") && !allowedLedgerImports[imp] {
		return fmt.Errorf("%s: из модуля ledger разрешены только %s, %s/api/ledgerv1 и %s/ledgerclient", imp, ledgerModule, ledgerModule, ledgerModule)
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

// Gateway знает только публичные пакеты ledger (корневой, ledgerv1, ledgerclient) и auth (authv1, token):
// ни БД, ни Redis, ни internal-пакетов.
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
