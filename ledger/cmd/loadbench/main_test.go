package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerapp"
	"github.com/AndreyQuantum/golang-study-ms/ledger/ledgerclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseFlagsDefaults(t *testing.T) {
	c, err := parseFlags(nil, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, 3000, c.n)
	assert.Equal(t, 8, c.conc)
	assert.Equal(t, methodReport, c.method)
	assert.Equal(t, "2026-01-01", c.from.Format(dateLayout))
	assert.False(t, c.seed)
	assert.Equal(t, 30*time.Second, c.rpcTimeout)
}

func TestParseFlagsValues(t *testing.T) {
	c, err := parseFlags([]string{"-method", "report", "-n", "10", "-c", "2", "-user", "5", "-seed", "-from", "2025-09-01", "-to", "2025-09-30", "-metrics", "h:1"}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, methodReport, c.method)
	assert.Equal(t, 10, c.n)
	assert.Equal(t, 2, c.conc)
	assert.EqualValues(t, 5, c.userID)
	assert.True(t, c.seed)
	assert.Equal(t, "h:1", c.metricsAddr)
}

func TestParseFlagsErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"метод":          {"-method", "x"},
		"период":         {"-from", "2026-02-01", "-to", "2026-01-01"},
		"дата":           {"-from", "01.01.2026"},
		"запросов":       {"-n", "0"},
		"параллельность": {"-c", "0"},
		"пользователь":   {"-user", "0"},
		"лишнее":         {"extra"},
		"засев":          {"-seed-txs", "0"},
		"таймаут":        {"-timeout", "0s"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseFlags(args, io.Discard)
			assert.Error(t, err)
		})
	}
	_, err := parseFlags([]string{"-h"}, io.Discard)
	assert.True(t, errors.Is(err, flag.ErrHelp))
}

const sample = `# HELP ledger_cache_reads_total x
# TYPE ledger_cache_reads_total counter
ledger_cache_reads_total{cache="report",result="hit"} 90
ledger_cache_reads_total{cache="report",result="miss"} 10
ledger_cache_reads_total{cache="other",result="hit"} 5
# HELP ledger_cache_source_duration_seconds x
# TYPE ledger_cache_source_duration_seconds histogram
ledger_cache_source_duration_seconds_bucket{cache="report",le="0.001"} 0
ledger_cache_source_duration_seconds_bucket{cache="report",le="0.002"} 50
ledger_cache_source_duration_seconds_bucket{cache="report",le="0.004"} 100
ledger_cache_source_duration_seconds_bucket{cache="report",le="+Inf"} 100
ledger_cache_source_duration_seconds_sum{cache="report"} 0.25
ledger_cache_source_duration_seconds_count{cache="report"} 100
ledger_cache_source_duration_seconds_bucket{cache="other",le="0.001"} 1
ledger_cache_source_duration_seconds_bucket{cache="other",le="0.002"} 1
ledger_cache_source_duration_seconds_bucket{cache="other",le="0.004"} 1
ledger_cache_source_duration_seconds_bucket{cache="other",le="+Inf"} 1
ledger_cache_source_duration_seconds_sum{cache="other"} 0.0005
ledger_cache_source_duration_seconds_count{cache="other"} 1
`

func TestParseMetricsHistAndCounter(t *testing.T) {
	s, err := parseMetrics(strings.NewReader(sample))
	require.NoError(t, err)

	assert.EqualValues(t, 90, s.counter("ledger_cache_reads_total", map[string]string{"cache": "report", "result": "hit"}))
	assert.EqualValues(t, 95, s.counter("ledger_cache_reads_total", map[string]string{"result": "hit"}), "метки фильтруют по подмножеству")
	assert.EqualValues(t, 0, s.counter("нет_такой", nil))

	h := s.hist("ledger_cache_source_duration_seconds", map[string]string{"cache": "report"})
	assert.EqualValues(t, 100, h.count)
	assert.InDelta(t, 0.0025, h.mean(), 1e-12)
	assert.InDelta(t, 0.002, h.quantile(0.5), 1e-12, "половина наблюдений в бакете до 2 мс")
	assert.InDelta(t, 0.0038, h.quantile(0.95), 1e-9, "p95 внутри бакета 2-4 мс: 2 + 2*(95-50)/50")

	all := s.hist("ledger_cache_source_duration_seconds", nil)
	assert.EqualValues(t, 101, all.count, "серии суммируются")
}

func TestParseMetricsError(t *testing.T) {
	_, err := parseMetrics(strings.NewReader("плохой формат {{{"))
	assert.Error(t, err)
}

func TestHistSub(t *testing.T) {
	before := hist{bounds: []float64{1, 2}, cum: []uint64{1, 2}, count: 2, sum: 3}
	after := hist{bounds: []float64{1, 2}, cum: []uint64{4, 7}, count: 7, sum: 10}
	d := after.sub(before)
	assert.EqualValues(t, 5, d.count)
	assert.InDelta(t, 7, d.sum, 1e-12)
	assert.Equal(t, []uint64{3, 5}, d.cum)
	// счётчики сбросились (перезапуск ledger): разность не уходит в минус
	r := before.sub(after)
	assert.EqualValues(t, 0, r.count)
}

func TestHistEmpty(t *testing.T) {
	var h hist
	assert.True(t, math.IsNaN(h.mean()))
	assert.True(t, math.IsNaN(h.quantile(0.95)))
	assert.Equal(t, "-", ms(h.mean()))
}

func TestQuantileInfBucket(t *testing.T) {
	h := hist{bounds: []float64{0.1, math.Inf(1)}, cum: []uint64{1, 10}, count: 10, sum: 5}
	assert.InDelta(t, 0.1, h.quantile(0.95), 1e-12, "в бакете +Inf отдаётся нижняя граница")
}

func TestPercentile(t *testing.T) {
	var d []time.Duration
	for i := 100; i >= 1; i-- {
		d = append(d, time.Duration(i)*time.Millisecond)
	}
	s := sortedCopy(d)
	assert.Equal(t, 100*time.Millisecond, d[0], "исходная выборка не изменилась")
	assert.Equal(t, 50*time.Millisecond, percentile(s, 0.5))
	assert.Equal(t, 95*time.Millisecond, percentile(s, 0.95))
	assert.Equal(t, 100*time.Millisecond, percentile(s, 1))
	assert.Equal(t, time.Duration(0), percentile(nil, 0.5))
}

func TestSeedAndMeasureInMemory(t *testing.T) {
	svc := ledgerapp.NewInMemory()
	cfg, err := parseFlags([]string{"-seed-txs", "2500", "-seed-budgets", "3", "-n", "40", "-c", "4", "-warmup", "5"}, io.Discard)
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, seed(context.Background(), svc, cfg, &out))
	assert.Contains(t, out.String(), "бюджетов 3, трат 2500")

	budgets, err := svc.ListBudgets(context.Background(), cfg.userID)
	require.NoError(t, err)
	assert.Len(t, budgets, 3)
	rep, err := svc.GetReportSummary(context.Background(), cfg.userID, cfg.from, cfg.to)
	require.NoError(t, err)
	assert.Greater(t, rep.Total, 0.0)

	scrapes := 0
	fake := func(string) (snapshot, error) {
		scrapes++
		return parseMetrics(strings.NewReader(sample))
	}
	for _, m := range []string{methodBudgets, methodReport} {
		cfg.method = m
		out.Reset()
		require.NoError(t, measure(context.Background(), svc, cfg, fake, &out))
		assert.Contains(t, out.String(), "успешно 40, ошибок 0")
		assert.Contains(t, out.String(), "клиент (end-to-end)")
		assert.Contains(t, out.String(), "source (расчёт из базы)")
		if m == methodReport {
			assert.NotContains(t, out.String(), "кеш бюджетов выключен")
		} else {
			// в образце метрик нет чтений cache="budgets": так выглядит ledger без LEDGER_CACHE_BUDGETS=on
			assert.Contains(t, out.String(), "кеш бюджетов выключен")
			assert.Contains(t, out.String(), "cache=budgets")
		}
	}
	assert.Equal(t, 4, scrapes, "по два снимка метрик на прогон")
}

func TestMeasureFailsWhenLedgerDown(t *testing.T) {
	cfg, err := parseFlags([]string{"-n", "5", "-warmup", "3"}, io.Discard)
	require.NoError(t, err)
	// сервис, где каждый вызов падает: прогрев должен остановить прогон
	err = measure(context.Background(), failing{}, cfg, func(string) (snapshot, error) { return nil, nil }, io.Discard)
	assert.ErrorContains(t, err, "прогрев")
}

func TestWaitReadyDeadAddressFailsWithinTimeout(t *testing.T) {
	conn, err := dial("127.0.0.1:1")
	require.NoError(t, err)
	defer conn.Close()
	start := time.Now()
	err = waitReady(context.Background(), conn, 500*time.Millisecond)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 3*time.Second, "ожидание ограничено одним -timeout, а не warmup/c*timeout")

	// после этого запросы без WaitForReady падают сразу
	cfg, err := parseFlags([]string{"-addr", "127.0.0.1:1", "-timeout", "1s", "-warmup", "40", "-c", "8"}, io.Discard)
	require.NoError(t, err)
	start = time.Now()
	_, errs := runLoad(context.Background(), ledgerclient.New(conn), cfg, 40)
	assert.Equal(t, int64(40), errs)
	assert.Less(t, time.Since(start), 3*time.Second)
}
