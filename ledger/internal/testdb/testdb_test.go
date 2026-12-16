package testdb

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/testenv"
)

// TestMain: подпроцесс-проба строгого режима (LEDGER_TEST_PROBE=1) обходит Main, чтобы проверять Open отдельно от него.
func TestMain(m *testing.M) {
	if os.Getenv("LEDGER_TEST_PROBE") == "1" {
		os.Exit(m.Run())
	}
	Main(m)
}

func TestOpenTruncatesTables(t *testing.T) {
	pool := Open(t)
	_, err := pool.Exec(`INSERT INTO budgets(user_id, category, limit_amount) VALUES(1, 'x', 1)`)
	require.NoError(t, err)

	pool2 := Open(t)
	var n int
	require.NoError(t, pool2.QueryRow(`SELECT COUNT(*) FROM budgets`).Scan(&n))
	assert.Equal(t, 0, n)
}

func TestMainHoldsAdvisoryLock(t *testing.T) {
	pool := Open(t)
	conn, err := pool.Conn(context.Background())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	var got bool
	require.NoError(t, conn.QueryRowContext(context.Background(), `SELECT pg_try_advisory_lock($1)`, lockKey).Scan(&got))
	assert.False(t, got, "блокировка прогона должна удерживаться процессом тестов")
}

// TestProbeOpen - проба для TestOpenStrictMode: без LEDGER_TEST_DATABASE_URL Open пропускает тест или проваливает его.
func TestProbeOpen(t *testing.T) {
	if os.Getenv("LEDGER_TEST_PROBE") != "1" {
		t.Skip("проба запускается только из TestOpenStrictMode")
	}
	Open(t)
	t.Log("Open вернул пул")
}

func TestOpenStrictMode(t *testing.T) {
	run := func(env ...string) (string, int) {
		return testenv.RunSelf(t, append([]string{"LEDGER_TEST_PROBE=1"}, env...), "-test.run=^TestProbeOpen$", "-test.v")
	}

	out, code := run()
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "SKIP: TestProbeOpen", "без строгого режима тест пропускается")

	out, code = run(testenv.EnvRequire + "=1")
	assert.Equal(t, 1, code, out)
	assert.Contains(t, out, "--- FAIL: TestProbeOpen")
	assert.Contains(t, out, envURL+" не задана")
	assert.NotContains(t, out, "Open вернул пул")
}

// TestMainStrictMode: Main без DSN просто запускает тесты, а в строгом режиме завершается с кодом 1, не запустив ни одного.
func TestMainStrictMode(t *testing.T) {
	out, code := testenv.RunSelf(t, nil, "-test.run=^TestProbeOpen$", "-test.v")
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "PASS")

	out, code = testenv.RunSelf(t, []string{testenv.EnvRequire + "=1"}, "-test.run=^TestProbeOpen$", "-test.v")
	assert.Equal(t, 1, code, out)
	assert.Contains(t, out, envURL+" не задана")
	assert.NotContains(t, out, "=== RUN", "в строгом режиме тесты не запускаются")
}
