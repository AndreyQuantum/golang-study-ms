package metrics_test

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/cache"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/domain"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/metrics"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/repository/memory"
	"github.com/AndreyQuantum/golang-study-ms/ledger/internal/service"
)

var day = func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }

// counter достаёт значение серии из реестра; если серии нет, тест падает.
func counter(t *testing.T, m *metrics.Metrics, name string, labels ...string) float64 {
	t.Helper()
	return find(t, m, name, labels...).GetCounter().GetValue()
}

// find возвращает серию с заданными метками.
func find(t *testing.T, m *metrics.Metrics, name string, labels ...string) *dto.Metric {
	t.Helper()
	families, err := m.Registry().Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
	metric:
		for _, mt := range f.GetMetric() {
			lp := mt.GetLabel()
			if len(lp) != len(labels)/2 {
				continue
			}
			for i := 0; i < len(labels); i += 2 {
				found := false
				for _, l := range lp {
					if l.GetName() == labels[i] && l.GetValue() == labels[i+1] {
						found = true
					}
				}
				if !found {
					continue metric
				}
			}
			return mt
		}
	}
	t.Fatalf("серия %s%v не найдена", name, labels)
	return nil
}

func TestSeriesExistFromStart(t *testing.T) {
	m := metrics.New()
	srv := httptest.NewRecorder()
	m.Handler().ServeHTTP(srv, httptest.NewRequest("GET", "/metrics", nil))
	body, _ := io.ReadAll(srv.Result().Body)
	text := string(body)
	for _, c := range []string{"report", "budgets"} {
		for _, r := range []string{"hit", "miss", "error", "bypass"} {
			assert.Contains(t, text, `ledger_cache_reads_total{cache="`+c+`",result="`+r+`"} 0`)
		}
		for _, r := range []string{"ok", "error", "bypass"} {
			assert.Contains(t, text, `ledger_cache_writes_total{cache="`+c+`",result="`+r+`"} 0`)
		}
	}
	for _, r := range []string{"ok", "error", "aborted"} {
		assert.Contains(t, text, `ledger_cache_probes_total{result="`+r+`"} 0`)
	}
	assert.Contains(t, text, "ledger_cache_state 0")
	for _, op := range []string{"get", "set"} {
		assert.Contains(t, text, `ledger_cache_op_duration_seconds_count{cache="budgets",op="`+op+`"} 0`)
	}
	assert.Contains(t, text, `ledger_cache_source_duration_seconds_count{cache="report"} 0`)
	assert.Contains(t, text, "ledger_cache_revision_read_duration_seconds_count 0")
	assert.Contains(t, text, `ledger_cache_op_duration_seconds_bucket{cache="report",op="get",le="0.0001"} 0`)
	assert.Contains(t, text, "ledger_cache_invalidation_errors_total 0")
	assert.Contains(t, text, "ledger_cache_revision_read_errors_total 0")
	assert.Contains(t, text, "go_goroutines", "Go-коллектор подключён")
	assert.Equal(t, 200, srv.Code)
}

func TestMetricsMethods(t *testing.T) {
	m := metrics.New()
	m.Read("report", "hit")
	m.Read("report", "hit")
	m.Write("budgets", "error")
	m.InvalidationError()
	m.RevisionReadError()
	m.RevisionReadError()
	assert.EqualValues(t, 2, counter(t, m, "ledger_cache_reads_total", "cache", "report", "result", "hit"))
	assert.EqualValues(t, 1, counter(t, m, "ledger_cache_writes_total", "cache", "budgets", "result", "error"))
	assert.EqualValues(t, 1, counter(t, m, "ledger_cache_invalidation_errors_total"))
	assert.EqualValues(t, 2, counter(t, m, "ledger_cache_revision_read_errors_total"))
}

func TestStateProbesAndDurations(t *testing.T) {
	m := metrics.New()
	m.CacheState(service.StateProbing)
	m.Probe(service.ProbeAborted)
	m.CacheOp("report", "get", 2*time.Millisecond)
	m.CacheOp("report", "get", 3*time.Millisecond)
	m.RevisionRead(time.Millisecond)
	m.Source("budgets", 5*time.Millisecond)
	assert.EqualValues(t, 2, gauge(t, m, "ledger_cache_state"))
	assert.EqualValues(t, 1, counter(t, m, "ledger_cache_probes_total", "result", "aborted"))
	assert.Equal(t, 4, testutil.CollectAndCount(m.Registry(), "ledger_cache_op_duration_seconds"), "новых серий не появилось")
	count, sum := histogram(t, m, "ledger_cache_op_duration_seconds", "cache", "report", "op", "get")
	assert.EqualValues(t, 2, count)
	assert.InDelta(t, 0.005, sum, 1e-9)
	count, sum = histogram(t, m, "ledger_cache_revision_read_duration_seconds")
	assert.EqualValues(t, 1, count)
	assert.Positive(t, sum)
	count, sum = histogram(t, m, "ledger_cache_source_duration_seconds", "cache", "budgets")
	assert.EqualValues(t, 1, count)
	assert.InDelta(t, 0.005, sum, 1e-9)
}

// gauge и histogram достают значения серий из реестра.
func gauge(t *testing.T, m *metrics.Metrics, name string) float64 {
	t.Helper()
	return find(t, m, name).GetGauge().GetValue()
}

func histogram(t *testing.T, m *metrics.Metrics, name string, labels ...string) (uint64, float64) {
	t.Helper()
	h := find(t, m, name, labels...).GetHistogram()
	return h.GetSampleCount(), h.GetSampleSum()
}

// TestDecoratorFeedsPrometheus: декоратор на настоящих метриках: miss, hit, ошибка Redis и пауза видны в счётчиках.
func TestDecoratorFeedsPrometheus(t *testing.T) {
	mr := miniredis.RunT(t)
	c := cache.New(cache.Config{Addr: mr.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	st := memory.New()
	inner := service.New(st.Repos(), st)
	m := metrics.New()
	svc := service.NewCached(inner, c, st.Repos().Revisions, service.WithMetrics(m))
	ctx := context.Background()

	_, err := svc.AddTransaction(ctx, 1, domain.Transaction{Amount: 5, Category: "food", Date: day(1)})
	require.NoError(t, err)
	for range 2 {
		_, err = svc.GetReportSummary(ctx, 1, day(1), day(31))
		require.NoError(t, err)
	}
	assert.EqualValues(t, 1, counter(t, m, "ledger_cache_reads_total", "cache", "report", "result", "miss"))
	assert.EqualValues(t, 1, counter(t, m, "ledger_cache_reads_total", "cache", "report", "result", "hit"))
	assert.EqualValues(t, 1, counter(t, m, "ledger_cache_writes_total", "cache", "report", "result", "ok"))

	mr.Close() // Redis пропал: ошибка чтения, затем пауза
	_, err = svc.GetReportSummary(ctx, 1, day(1), day(30))
	require.NoError(t, err)
	_, err = svc.GetReportSummary(ctx, 1, day(1), day(30))
	require.NoError(t, err)
	assert.EqualValues(t, 1, counter(t, m, "ledger_cache_reads_total", "cache", "report", "result", "error"))
	assert.EqualValues(t, 1, counter(t, m, "ledger_cache_reads_total", "cache", "report", "result", "bypass"))
	assert.EqualValues(t, 2, counter(t, m, "ledger_cache_writes_total", "cache", "report", "result", "bypass"))
	assert.Zero(t, counter(t, m, "ledger_cache_invalidation_errors_total"))
}

func TestTextExposition(t *testing.T) {
	m := metrics.New()
	m.Read("budgets", "miss")
	err := testutil.GatherAndCompare(m.Registry(), strings.NewReader(`
# HELP ledger_cache_invalidation_errors_total Записи, которые не смогли поднять ревизию пользователя (транзакция откатана, клиент получил ошибку).
# TYPE ledger_cache_invalidation_errors_total counter
ledger_cache_invalidation_errors_total 0
`), "ledger_cache_invalidation_errors_total")
	require.NoError(t, err)
}
