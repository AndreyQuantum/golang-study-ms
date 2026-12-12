package repotest_test

import (
	"testing"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/memory"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/repotest"
)

// Самопроверка контракт-теста на эталонной реализации в памяти: сам набор сценариев согласован
// (PostgreSQL проходит его же в repository/pg, когда задана LEDGER_TEST_DATABASE_URL).
func TestSuitesOnMemory(t *testing.T) {
	factory := func(t *testing.T) (domain.Repos, domain.TxManager) {
		st := memory.New()
		return st.Repos(), st
	}
	t.Run("budgets", func(t *testing.T) { repotest.RunBudgetSuite(t, factory) })
	t.Run("expenses", func(t *testing.T) { repotest.RunExpenseSuite(t, factory) })
	t.Run("tx", func(t *testing.T) { repotest.RunTxSuite(t, factory) })
	t.Run("isolation", func(t *testing.T) { repotest.RunIsolationSuite(t, factory) })
}
