package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/testdb"
)

func TestMain(m *testing.M) { testdb.Main(m) }

var testDate = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	// hit/miss кеша пишутся slog на уровне Debug: включаем его на время теста
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old); log.SetOutput(os.Stderr) })
	return &buf
}

// integrationEnv поднимает чистую тестовую БД и miniredis и направляет в них переменные окружения фабрики.
func integrationEnv(t *testing.T) (*sql.DB, *miniredis.Miniredis) {
	t.Helper()
	pool := testdb.Open(t)
	mr := miniredis.RunT(t)
	t.Setenv("DATABASE_URL", os.Getenv("LEDGER_TEST_DATABASE_URL"))
	t.Setenv("REDIS_ADDR", mr.Addr())
	t.Setenv("REDIS_DB", "")
	return pool, mr
}

func TestNewBadDatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:y@127.0.0.1:1/z?sslmode=disable")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	svc, closeFn, err := New(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connect to PostgreSQL")
	assert.Nil(t, svc)
	assert.Nil(t, closeFn)
}

func TestNewCancelledContext(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:y@127.0.0.1:1/z?sslmode=disable")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	svc, closeFn, err := New(ctx)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled, "ctx должен дойти до Ping")
	assert.Nil(t, svc)
	assert.Nil(t, closeFn)
}

func TestNewConnects(t *testing.T) {
	_, _ = integrationEnv(t)
	buf := captureLog(t)

	svc, closeFn, err := New(context.Background())
	require.NoError(t, err)
	require.NotNil(t, svc)
	require.NotNil(t, closeFn)
	assert.Contains(t, buf.String(), "connected to PostgreSQL")
	assert.Contains(t, buf.String(), "connected to Redis")
	assert.NotContains(t, buf.String(), "postgres:postgres@", "пароль не должен попадать в лог")

	require.NoError(t, svc.SetBudget(context.Background(), testUser, domain.Budget{Category: "food", Limit: 10}))
	got, err := svc.ListBudgets(context.Background(), testUser)
	require.NoError(t, err)
	assert.Len(t, got, 1)

	assert.NoError(t, closeFn())
	assert.NoError(t, closeFn(), "повторный вызов closeFn безопасен")
}

// TestNewRedisDown: ledger стартует без Redis (предупреждение в логе), запись и отчёт работают из базы.
func TestNewRedisDown(t *testing.T) {
	_, _ = integrationEnv(t)
	t.Setenv("REDIS_ADDR", "127.0.0.1:1")
	buf := captureLog(t)

	svc, closeFn, err := New(context.Background())
	require.NoError(t, err)
	require.NotNil(t, svc)
	t.Cleanup(func() { _ = closeFn() })
	assert.Contains(t, buf.String(), "WARNING: Redis unavailable")
	assert.NotContains(t, buf.String(), "connected to Redis")

	ctx := context.Background()
	start := time.Now()
	_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 12.5, Category: "food", Date: testDate})
	require.NoError(t, err, "запись не должна зависеть от Redis")
	report, err := svc.GetReportSummary(ctx, testUser, testDate, testDate)
	require.NoError(t, err, "отчёт считается из базы")
	assert.Equal(t, 12.5, report.Total)
	assert.Less(t, time.Since(start), 2*time.Second, "недоступный Redis не должен тормозить запросы")
}

func TestNewBadRedisDB(t *testing.T) {
	_, _ = integrationEnv(t)
	t.Setenv("REDIS_DB", "abc")

	svc, closeFn, err := New(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cache config")
	assert.Nil(t, svc)
	assert.Nil(t, closeFn)
}

func schemaSnapshot(t *testing.T, pool *sql.DB) (tables []string, version int64) {
	t.Helper()
	rows, err := pool.Query(`SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' ORDER BY table_name`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		tables = append(tables, name)
	}
	require.NoError(t, rows.Err())
	require.NoError(t, pool.QueryRow(`SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version`).Scan(&version))
	return tables, version
}

func TestNewDoesNotMigrate(t *testing.T) {
	pool, _ := integrationEnv(t)
	tablesBefore, versionBefore := schemaSnapshot(t, pool)
	require.Contains(t, tablesBefore, "budgets", "тестовая БД должна быть уже мигрирована (goose up)")

	_, closeFn, err := New(context.Background())
	require.NoError(t, err)
	require.NoError(t, closeFn())

	tablesAfter, versionAfter := schemaSnapshot(t, pool)
	assert.Equal(t, tablesBefore, tablesAfter)
	assert.Equal(t, versionBefore, versionAfter)
}

func TestLimitOverPg(t *testing.T) {
	_, _ = integrationEnv(t)
	captureLog(t)
	svc, closeFn, err := New(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	ctx := context.Background()

	t.Run("float noise", func(t *testing.T) {
		require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "noise", Limit: 0.30}))
		for _, amount := range []float64{0.10, 0.20} {
			_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: amount, Category: "noise", Date: testDate})
			require.NoError(t, err)
		}
		_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 0.01, Category: "noise", Date: testDate})
		assert.ErrorIs(t, err, domain.ErrBudgetExceeded)
	})

	t.Run("within and exceeding", func(t *testing.T) {
		require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))
		_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 60, Category: "food", Date: testDate})
		require.NoError(t, err)
		_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 50, Category: "food", Date: testDate})
		require.ErrorIs(t, err, domain.ErrBudgetExceeded)
		_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 40, Category: "food", Date: testDate})
		require.NoError(t, err, "ровно в лимит")

		list, err := svc.ListTransactions(ctx, testUser)
		require.NoError(t, err)
		assert.Len(t, list, 4, "две строки noise и две food, отклонённая не вставлена")
	})

	t.Run("without budget", func(t *testing.T) {
		_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 1e6, Category: "health", Date: testDate})
		assert.NoError(t, err)
	})

	t.Run("raised limit", func(t *testing.T) {
		require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "raise", Limit: 100}))
		_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 100, Category: "raise", Date: testDate})
		require.NoError(t, err)
		_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 50, Category: "raise", Date: testDate})
		require.ErrorIs(t, err, domain.ErrBudgetExceeded)
		require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "raise", Limit: 200}))
		_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 50, Category: "raise", Date: testDate})
		assert.NoError(t, err)
	})
}

func TestConcurrentAddRespectsLimit(t *testing.T) {
	pool, _ := integrationEnv(t)
	captureLog(t)
	svc, closeFn, err := New(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	ctx := context.Background()
	require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))

	const workers = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 30, Category: "food", Date: testDate})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	ok := 0
	for err := range errs {
		if err == nil {
			ok++
			continue
		}
		assert.True(t, errors.Is(err, domain.ErrBudgetExceeded), "неожиданная ошибка: %v", err)
	}
	assert.Equal(t, 3, ok)

	var sum float64
	require.NoError(t, pool.QueryRow(`SELECT COALESCE(SUM(amount), 0)::float8 FROM expenses`).Scan(&sum))
	assert.Equal(t, 90.0, sum)
}

func TestReportSurvivesRedisFailure(t *testing.T) {
	_, mr := integrationEnv(t)
	buf := captureLog(t)
	svc, closeFn, err := New(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	ctx := context.Background()

	_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 12.5, Category: "food", Date: testDate})
	require.NoError(t, err)

	first, err := svc.GetReportSummary(ctx, testUser, testDate, testDate)
	require.NoError(t, err)
	_, err = svc.GetReportSummary(ctx, testUser, testDate, testDate)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "cache hit")

	mr.Close()

	got, err := svc.GetReportSummary(ctx, testUser, testDate, testDate)
	require.NoError(t, err, "отчёт должен отдаваться из БД при недоступном Redis")
	assert.Equal(t, first, got)
	assert.Contains(t, buf.String(), "falling back to database")
}

func TestImportRespectsLimitOverPg(t *testing.T) {
	pool, _ := integrationEnv(t)
	captureLog(t)
	svc, closeFn, err := New(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	ctx := context.Background()
	require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100}))

	txs := make([]domain.Transaction, 20)
	for i := range txs {
		txs[i] = domain.Transaction{Amount: 10, Category: "food", Date: testDate}
	}
	summary, err := svc.ImportTransactions(ctx, testUser, txs, 8)
	require.NoError(t, err)
	assert.Equal(t, 10, summary.Accepted)
	assert.Equal(t, 10, summary.Rejected)
	for _, e := range summary.Errors {
		assert.True(t, errors.Is(e, domain.ErrBudgetExceeded), "неожиданная ошибка: %v", e)
	}

	var sum float64
	require.NoError(t, pool.QueryRow(`SELECT COALESCE(SUM(amount), 0)::float8 FROM expenses`).Scan(&sum))
	assert.Equal(t, 100.0, sum)
}

func TestImportCanceledContextOverPg(t *testing.T) {
	pool, _ := integrationEnv(t)
	captureLog(t)
	svc, closeFn, err := New(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	txs := []domain.Transaction{{Amount: 10, Category: "food", Date: testDate}}
	summary, err := svc.ImportTransactions(ctx, testUser, txs, 4)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, summary.Accepted+summary.Rejected)

	var n int
	require.NoError(t, pool.QueryRow(`SELECT COUNT(*) FROM expenses`).Scan(&n))
	assert.Zero(t, n)
}

func TestReportWithBudgetsOverPg(t *testing.T) {
	pool, _ := integrationEnv(t)
	captureLog(t)
	svc, closeFn, err := New(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	ctx := context.Background()

	require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "еда", Limit: 500}))
	require.NoError(t, svc.SetBudget(ctx, testUser, domain.Budget{Category: "кино", Limit: 100}))
	_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 450, Category: "еда", Date: testDate})
	require.NoError(t, err)
	_, err = svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 10, Category: "такси", Date: testDate})
	require.NoError(t, err)
	// перерасход в обход сервиса: отчёт показывает процент больше 100
	_, err = pool.ExecContext(ctx, `INSERT INTO expenses (user_id, amount, category, date) VALUES (1, 300, 'кино', $1)`, testDate)
	require.NoError(t, err)

	got, err := svc.GetReportSummary(ctx, testUser, testDate, testDate)
	require.NoError(t, err)
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, `{"from":"2026-10-01","to":"2026-10-01","total":760,"categories":[
		{"category":"еда","total":450,"budget":500,"percent_of_budget":90},
		{"category":"кино","total":300,"budget":100,"percent_of_budget":300},
		{"category":"такси","total":10}]}`, string(raw))

	// бюджет без расходов за период: total 0 и процент 0
	other := testDate.AddDate(0, 0, 1)
	got, err = svc.GetReportSummary(ctx, testUser, other, other)
	require.NoError(t, err)
	raw, err = json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, `{"from":"2026-10-02","to":"2026-10-02","total":0,"categories":[
		{"category":"еда","total":0,"budget":500,"percent_of_budget":0},
		{"category":"кино","total":0,"budget":100,"percent_of_budget":0}]}`, string(raw))
}

// TestReportCacheRevisionOverPg: запись поднимает ревизию в PostgreSQL, и следующее чтение идёт по новому ключу.
// Redis при записи не трогается: старые ключи остаются до TTL, но их никто не читает.
func TestReportCacheRevisionOverPg(t *testing.T) {
	pool, mr := integrationEnv(t)
	buf := captureLog(t)
	svc, closeFn, err := New(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeFn() })
	ctx := context.Background()

	revision := func() int {
		var rev int
		err := pool.QueryRow(`SELECT COALESCE(MAX(revision), 0) FROM user_revisions WHERE user_id = $1`, testUser).Scan(&rev)
		require.NoError(t, err)
		return rev
	}
	keyAt := func(rev int) string { return fmt.Sprintf("report:summary:1:r%d:2026-10-01:2026-10-01", rev) }

	writes := []struct {
		name string
		op   func() error
	}{
		{"add transaction", func() error {
			_, err := svc.AddTransaction(ctx, testUser, domain.Transaction{Amount: 1, Category: "food", Date: testDate})
			return err
		}},
		{"bulk import", func() error {
			_, err := svc.ImportTransactions(ctx, testUser, []domain.Transaction{{Amount: 1, Category: "food", Date: testDate}}, 2)
			return err
		}},
		{"csv import", func() error {
			_, err := svc.ImportTransactionsCSV(ctx, testUser, []byte("date,category,amount\n2026-10-01,food,1\n"), 2)
			return err
		}},
		{"set budget", func() error {
			return svc.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 100})
		}},
	}
	want := 0.0
	for _, w := range writes {
		t.Run(w.name, func(t *testing.T) {
			_, err := svc.GetReportSummary(ctx, testUser, testDate, testDate)
			require.NoError(t, err)
			before := revision()
			require.True(t, mr.Exists(keyAt(before)), "отчёт закеширован под текущей ревизией")

			require.NoError(t, w.op())
			assert.Greater(t, revision(), before, "запись поднимает ревизию в БД")
			assert.True(t, mr.Exists(keyAt(before)), "старый ключ не удаляется: Redis при записи не трогается")
			assert.False(t, mr.Exists(keyAt(revision())), "по новой ревизии отчёта в кеше ещё нет")

			if w.name != "set budget" {
				want++
			}
			got, err := svc.GetReportSummary(ctx, testUser, testDate, testDate)
			require.NoError(t, err)
			assert.Equal(t, want, got.Total)
		})
	}
	assert.Equal(t, len(writes)+1, strings.Count(buf.String(), `msg="cache miss"`))
}

// testUser - пользователь, от имени которого тесты вызывают сервис.
const testUser int64 = 1

// TestOpenExposesMetrics: Open отдаёт обработчик метрик, и счётчики кеша растут по ходу запросов.
func TestOpenExposesMetrics(t *testing.T) {
	integrationEnv(t)
	captureLog(t)
	a, err := Open(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	ctx := context.Background()

	_, err = a.Service.AddTransaction(ctx, testUser, domain.Transaction{Amount: 1, Category: "food", Date: testDate})
	require.NoError(t, err)
	for range 2 {
		_, err = a.Service.GetReportSummary(ctx, testUser, testDate, testDate)
		require.NoError(t, err)
	}

	rec := httptest.NewRecorder()
	a.MetricsHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	assert.Contains(t, body, `ledger_cache_reads_total{cache="report",result="miss"} 1`)
	assert.Contains(t, body, `ledger_cache_reads_total{cache="report",result="hit"} 1`)
	assert.Contains(t, body, `ledger_cache_writes_total{cache="report",result="ok"} 1`)
	assert.Contains(t, body, "ledger_cache_invalidation_errors_total 0")
}

// budgetsCacheKeys - ключи кеша бюджетов в miniredis.
func budgetsCacheKeys(mr *miniredis.Miniredis) []string {
	var keys []string
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, "budgets:") {
			keys = append(keys, k)
		}
	}
	return keys
}

// TestOpenBudgetsCacheModes: LEDGER_CACHE_BUDGETS управляет кешем списка бюджетов. По умолчанию (и off) список идёт из базы
// без Redis, при on кешируется под ключом budgets:<user>:r<ревизия>. Режим пишется в лог при старте.
func TestOpenBudgetsCacheModes(t *testing.T) {
	for _, tc := range []struct {
		env     string
		on      bool
		logLine string
	}{
		{"", false, "budgets list cache: off"},
		{"off", false, "budgets list cache: off"},
		{"0", false, "budgets list cache: off"},
		{"on", true, "budgets list cache: on"},
		{"true", true, "budgets list cache: on"},
		{"1", true, "budgets list cache: on"},
	} {
		t.Run("LEDGER_CACHE_BUDGETS="+tc.env, func(t *testing.T) {
			_, mr := integrationEnv(t)
			t.Setenv("LEDGER_CACHE_BUDGETS", tc.env)
			buf := captureLog(t)
			a, err := Open(context.Background())
			require.NoError(t, err)
			t.Cleanup(func() { _ = a.Close() })
			assert.Contains(t, buf.String(), tc.logLine)

			ctx := context.Background()
			require.NoError(t, a.Service.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 10}))
			for range 2 {
				got, err := a.Service.ListBudgets(ctx, testUser)
				require.NoError(t, err)
				require.Len(t, got, 1)
				assert.Equal(t, testUser, got[0].UserID)
			}
			if tc.on {
				assert.Len(t, budgetsCacheKeys(mr), 1, "список бюджетов лежит в Redis")
			} else {
				assert.Empty(t, budgetsCacheKeys(mr), "без флага Redis список бюджетов не видит")
			}

			// новый лимит виден сразу в обоих режимах
			require.NoError(t, a.Service.SetBudget(ctx, testUser, domain.Budget{Category: "food", Limit: 20}))
			got, err := a.Service.ListBudgets(ctx, testUser)
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, 20.0, got[0].Limit)
		})
	}
}

func TestOpenBadBudgetsCacheValue(t *testing.T) {
	_, _ = integrationEnv(t)
	t.Setenv("LEDGER_CACHE_BUDGETS", "maybe")

	a, err := Open(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "LEDGER_CACHE_BUDGETS")
	assert.Nil(t, a)
}
