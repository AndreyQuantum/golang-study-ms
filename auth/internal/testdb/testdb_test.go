package testdb

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain: подпроцесс-проба строгого режима (AUTH_TEST_PROBE=1) обходит Main, чтобы проверять Open отдельно от него.
func TestMain(m *testing.M) {
	if os.Getenv("AUTH_TEST_PROBE") == "1" {
		os.Exit(m.Run())
	}
	Main(m)
}

// runSelf запускает тестовый бинарь с окружением env поверх текущего (AUTH_TEST_* родителя убираются).
func runSelf(t *testing.T, env []string, args ...string) (out string, code int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AUTH_TEST_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	b, err := cmd.CombinedOutput()
	if err == nil {
		return string(b), 0
	}
	var ee *exec.ExitError
	require.ErrorAs(t, err, &ee, "запуск тестового бинаря")
	return string(b), ee.ExitCode()
}

func TestStrict(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "false": false, "1": true, "true": true} {
		t.Setenv(EnvRequire, value)
		assert.Equal(t, want, Strict(), "значение %q", value)
	}
}

func TestOpenTruncatesUsers(t *testing.T) {
	pool := Open(t)
	_, err := pool.Exec(`INSERT INTO users(email, password_hash) VALUES('x@example.com', 'h')`)
	require.NoError(t, err)

	var n int
	require.NoError(t, Open(t).QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n))
	assert.Equal(t, 0, n)
}

// TestProbeOpen - проба для TestOpenStrictMode: без AUTH_TEST_DATABASE_URL Open пропускает тест или проваливает его.
func TestProbeOpen(t *testing.T) {
	if os.Getenv("AUTH_TEST_PROBE") != "1" {
		t.Skip("проба запускается только из TestOpenStrictMode")
	}
	Open(t)
	t.Log("Open вернул пул")
}

func TestOpenStrictMode(t *testing.T) {
	run := func(env ...string) (string, int) {
		return runSelf(t, append([]string{"AUTH_TEST_PROBE=1"}, env...), "-test.run=^TestProbeOpen$", "-test.v")
	}

	out, code := run()
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "SKIP: TestProbeOpen", "без строгого режима тест пропускается")

	out, code = run(EnvRequire + "=1")
	assert.Equal(t, 1, code, out)
	assert.Contains(t, out, "--- FAIL: TestProbeOpen")
	assert.Contains(t, out, EnvURL+" не задана")
	assert.NotContains(t, out, "Open вернул пул")
}

// TestMainStrictMode: Main без DSN просто запускает тесты, а в строгом режиме завершается с кодом 1, не запустив ни одного.
func TestMainStrictMode(t *testing.T) {
	out, code := runSelf(t, nil, "-test.run=^TestProbeOpen$", "-test.v")
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "PASS")

	out, code = runSelf(t, []string{EnvRequire + "=1"}, "-test.run=^TestProbeOpen$", "-test.v")
	assert.Equal(t, 1, code, out)
	assert.Contains(t, out, EnvURL+" не задана")
	assert.NotContains(t, out, "=== RUN", "в строгом режиме тесты не запускаются")
}
