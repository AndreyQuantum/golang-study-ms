package testenv

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStrict(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "false": false, "мусор": false, "1": true, "true": true} {
		t.Setenv(EnvRequire, value)
		assert.Equal(t, want, Strict(), "значение %q", value)
	}
}

// TestProbeSkipOrFail - проба для TestSkipOrFailModes: в обычном запуске пропускается.
func TestProbeSkipOrFail(t *testing.T) {
	if os.Getenv("LEDGER_TEST_PROBE") != "1" {
		t.Skip("проба запускается только из TestSkipOrFailModes")
	}
	Env(t, "LEDGER_TEST_NEVER_SET")
	t.Log("тест дошёл до конца")
}

func TestSkipOrFailModes(t *testing.T) {
	run := func(env ...string) (string, int) {
		return RunSelf(t, append([]string{"LEDGER_TEST_PROBE=1"}, env...), "-test.run=^TestProbeSkipOrFail$", "-test.v")
	}

	out, code := run()
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "SKIP", "без строгого режима тест пропускается")
	assert.Contains(t, out, "LEDGER_TEST_NEVER_SET не задана")

	out, code = run(EnvRequire + "=1")
	require.Equal(t, 1, code, out)
	assert.Contains(t, out, "--- FAIL: TestProbeSkipOrFail", "в строгом режиме тест падает")
	assert.Contains(t, out, "LEDGER_TEST_NEVER_SET не задана")
	assert.NotContains(t, out, "тест дошёл до конца")
}
