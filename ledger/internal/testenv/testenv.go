// Package testenv - строгий режим интеграционных тестов. Импортируется только из _test.go файлов и тестовых хелперов.
//
// Интеграционные тесты (PostgreSQL, Redis) без своих переменных окружения пропускаются: так go test ./... работает
// на чистой машине. В CI пропуск опасен: сломанный сервис или забытая переменная дали бы зелёный прогон без проверок.
// Поэтому при LEDGER_TEST_REQUIRE_INTEGRATION=1 отсутствие DSN или адреса Redis считается ошибкой.
package testenv

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// EnvRequire - переменная строгого режима: любое значение, которое strconv.ParseBool читает как истину (1, true).
const EnvRequire = "LEDGER_TEST_REQUIRE_INTEGRATION"

// Strict сообщает, включён ли строгий режим.
func Strict() bool {
	v, err := strconv.ParseBool(os.Getenv(EnvRequire))
	return err == nil && v
}

// SkipOrFail пропускает тест, а в строгом режиме проваливает его: интеграционному тесту не хватает окружения.
func SkipOrFail(t testing.TB, msg string) {
	t.Helper()
	if Strict() {
		t.Fatalf("%s (строгий режим %s: тест нельзя пропускать)", msg, EnvRequire)
	}
	t.Skip(msg)
}

// Env возвращает значение переменной окружения интеграционного теста или пропускает/проваливает тест (см. SkipOrFail).
func Env(t testing.TB, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		SkipOrFail(t, name+" не задана")
	}
	return v
}

// RunSelf запускает тот же тестовый бинарь с аргументами args и окружением env поверх текущего (переменные
// LEDGER_TEST_* родителя убираются) и возвращает объединённый вывод и код выхода. Нужен тестам строгого режима:
// провал t.Fatal и os.Exit(1) нельзя проверить внутри того же процесса.
func RunSelf(t testing.TB, env []string, args ...string) (out string, code int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "LEDGER_TEST_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	b, err := cmd.CombinedOutput()
	if err == nil {
		return string(b), 0
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("запуск тестового бинаря: %v", err)
	}
	return string(b), ee.ExitCode()
}
