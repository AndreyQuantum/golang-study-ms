package migrations

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFSHoldsAllMigrations(t *testing.T) {
	embedded, err := fs.Glob(FS, "*.sql")
	require.NoError(t, err)
	onDisk, err := filepath.Glob("*.sql")
	require.NoError(t, err)

	assert.Equal(t, []string{"00001_create_budgets.sql", "00002_create_expenses.sql", "00003_user_scope.sql", "00004_amount_positive.sql", "00005_user_revisions.sql"}, embedded)
	assert.Equal(t, onDisk, embedded, "все .sql каталога встроены")

	for _, name := range embedded {
		want, err := os.ReadFile(name)
		require.NoError(t, err)
		got, err := fs.ReadFile(FS, name)
		require.NoError(t, err)
		assert.Equal(t, string(want), string(got), name)
		assert.Contains(t, string(got), "-- +goose Up", name)
	}
}
