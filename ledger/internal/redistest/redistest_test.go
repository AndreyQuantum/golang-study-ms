package redistest

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/testenv"
)

// TestProbeAddr - проба для TestAddrStrictMode: без LEDGER_TEST_REDIS_ADDR Addr пропускает тест или проваливает его.
func TestProbeAddr(t *testing.T) {
	if os.Getenv("LEDGER_TEST_PROBE") != "1" {
		t.Skip("проба запускается только из TestAddrStrictMode")
	}
	Addr(t)
	t.Log("Addr вернул адрес")
}

func TestAddrStrictMode(t *testing.T) {
	run := func(env ...string) (string, int) {
		return testenv.RunSelf(t, append([]string{"LEDGER_TEST_PROBE=1"}, env...), "-test.run=^TestProbeAddr$", "-test.v")
	}

	out, code := run()
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "SKIP: TestProbeAddr", "без строгого режима тест пропускается")

	out, code = run(testenv.EnvRequire + "=1")
	assert.Equal(t, 1, code, out)
	assert.Contains(t, out, "--- FAIL: TestProbeAddr")
	assert.Contains(t, out, "LEDGER_TEST_REDIS_ADDR не задана")
	assert.NotContains(t, out, "Addr вернул адрес")
}
