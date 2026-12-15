package loglevel

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	tests := map[string]slog.Level{
		"": slog.LevelInfo, "info": slog.LevelInfo, "DEBUG": slog.LevelDebug,
		" warn ": slog.LevelWarn, "error": slog.LevelError,
	}
	for in, want := range tests {
		got, err := Parse(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	_, err := Parse("verbose")
	assert.ErrorContains(t, err, "LOG_LEVEL")
}

func TestApply(t *testing.T) {
	prev, err := Apply("debug")
	require.NoError(t, err)
	t.Cleanup(func() { slog.SetLogLoggerLevel(prev) })
	assert.True(t, slog.Default().Enabled(nil, slog.LevelDebug))
	_, err = Apply("nope")
	assert.Error(t, err)
}
