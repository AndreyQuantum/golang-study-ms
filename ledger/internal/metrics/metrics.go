// Package metrics - метрики кеша ledger в формате Prometheus. Свой Registry (не глобальный): тесты не делят состояние,
// а в /metrics попадает только то, что собрано здесь, плюс Go- и process-коллекторы.
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Значения меток. Набор фиксирован: id пользователя и ключи в метки не попадают, иначе число серий росло бы без предела.
var (
	caches       = []string{"report", "budgets"}
	readResults  = []string{"hit", "miss", "error", "bypass"}
	writeResults = []string{"ok", "error", "bypass"}
)

// Metrics реализует service.CacheMetrics на счётчиках Prometheus.
type Metrics struct {
	reg            *prometheus.Registry
	reads          *prometheus.CounterVec
	writes         *prometheus.CounterVec
	invalidations  prometheus.Counter
	revisionErrors prometheus.Counter
}

// New создаёт метрики со своим реестром. Все серии сразу равны нулю, поэтому видны в /metrics до первого события.
func New() *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		reads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ledger_cache_reads_total",
			Help: "Чтения кеша по видам (report, budgets) и результату: hit, miss, error (Redis, таймаут, разбор значения), bypass (пауза после ошибки).",
		}, []string{"cache", "result"}),
		writes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ledger_cache_writes_total",
			Help: "Записи в кеш по видам и результату: ok, error, bypass (запись не пробовали после неудачного чтения или из-за паузы).",
		}, []string{"cache", "result"}),
		invalidations: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "ledger_cache_invalidation_errors_total",
			Help: "Записи, которые не смогли поднять ревизию пользователя (транзакция откатана, клиент получил ошибку).",
		}),
		revisionErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "ledger_cache_revision_read_errors_total",
			Help: "Не удалось прочитать ревизию пользователя: ответ отдан из базы без кеша.",
		}),
	}
	m.reg.MustRegister(m.reads, m.writes, m.invalidations, m.revisionErrors,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	for _, c := range caches {
		for _, r := range readResults {
			m.reads.WithLabelValues(c, r)
		}
		for _, r := range writeResults {
			m.writes.WithLabelValues(c, r)
		}
	}
	return m
}

// Read считает чтение кеша.
func (m *Metrics) Read(cache, result string) { m.reads.WithLabelValues(cache, result).Inc() }

// Write считает запись в кеш.
func (m *Metrics) Write(cache, result string) { m.writes.WithLabelValues(cache, result).Inc() }

// InvalidationError считает запись, не поднявшую ревизию.
func (m *Metrics) InvalidationError() { m.invalidations.Inc() }

// RevisionReadError считает неудачное чтение ревизии.
func (m *Metrics) RevisionReadError() { m.revisionErrors.Inc() }

// Registry отдаёт реестр: тесты читают счётчики через prometheus/testutil.
func (m *Metrics) Registry() *prometheus.Registry { return m.reg }

// Handler - HTTP-обработчик /metrics для этого реестра.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}
