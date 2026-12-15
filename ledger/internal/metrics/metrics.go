// Package metrics - метрики кеша ledger в формате Prometheus. Свой Registry (не глобальный): тесты не делят состояние,
// а в /metrics попадает только то, что собрано здесь, плюс Go- и process-коллекторы.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Значения меток. Набор фиксирован: id пользователя и ключи в метки не попадают, иначе число серий росло бы без предела.
var (
	caches       = []string{"report", "budgets"}
	readResults  = []string{"hit", "miss", "error", "bypass"}
	writeResults = []string{"ok", "error", "bypass"}
	probeResults = []string{"ok", "error", "aborted"}
	cacheOps     = []string{"get", "set"}
)

// opBuckets - границы гистограмм времени, секунды: от 0.1 мс (локальный Redis) до 0.5 с (больше cacheOpTimeout).
var opBuckets = []float64{0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5}

// Metrics реализует service.CacheMetrics на счётчиках Prometheus.
type Metrics struct {
	reg            *prometheus.Registry
	reads          *prometheus.CounterVec
	writes         *prometheus.CounterVec
	invalidations  prometheus.Counter
	revisionErrors prometheus.Counter
	state          prometheus.Gauge
	probes         *prometheus.CounterVec
	opDuration     *prometheus.HistogramVec
	revDuration    prometheus.Histogram
	srcDuration    *prometheus.HistogramVec
}

// New создаёт метрики со своим реестром. Все серии сразу равны нулю, поэтому видны в /metrics до первого события.
func New() *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		reads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ledger_cache_reads_total",
			Help: "Чтения кеша по видам (report, budgets; budgets только при LEDGER_CACHE_BUDGETS=on) и результату: hit, miss, error (Redis, таймаут, разбор значения), bypass (пауза после ошибки).",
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
		state: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "ledger_cache_state",
			Help: "Состояние кеша: 0 - работает, 1 - пауза после ошибки Redis, 2 - идёт пробный запрос после паузы.",
		}),
		probes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ledger_cache_probes_total",
			Help: "Пробные запросы после паузы по результату: ok (кеш снова работает), error (пауза заново), aborted (вердикта нет, слот свободен).",
		}, []string{"result"}),
		opDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "ledger_cache_op_duration_seconds",
			Help:    "Время GET и SET в Redis по видам кеша; только выполненные операции (без bypass), включая ошибки и таймауты.",
			Buckets: opBuckets,
		}, []string{"cache", "op"}),
		revDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "ledger_cache_revision_read_duration_seconds",
			Help:    "Время чтения ревизии пользователя из PostgreSQL.",
			Buckets: opBuckets,
		}),
		srcDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "ledger_cache_source_duration_seconds",
			Help:    "Время расчёта ответа из базы при промахе или в обход кеша; только успешные вызовы.",
			Buckets: opBuckets,
		}, []string{"cache"}),
	}
	m.reg.MustRegister(m.reads, m.writes, m.invalidations, m.revisionErrors,
		m.state, m.probes, m.opDuration, m.revDuration, m.srcDuration,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	for _, r := range probeResults {
		m.probes.WithLabelValues(r)
	}
	for _, c := range caches {
		for _, op := range cacheOps {
			m.opDuration.WithLabelValues(c, op)
		}
		m.srcDuration.WithLabelValues(c)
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

// CacheState выставляет состояние кеша (0 работает, 1 пауза, 2 проба).
func (m *Metrics) CacheState(state int) { m.state.Set(float64(state)) }

// Probe считает пробный запрос после паузы.
func (m *Metrics) Probe(result string) { m.probes.WithLabelValues(result).Inc() }

// CacheOp замеряет операцию с Redis.
func (m *Metrics) CacheOp(cache, op string, d time.Duration) {
	m.opDuration.WithLabelValues(cache, op).Observe(d.Seconds())
}

// RevisionRead замеряет чтение ревизии из PostgreSQL.
func (m *Metrics) RevisionRead(d time.Duration) { m.revDuration.Observe(d.Seconds()) }

// Source замеряет расчёт ответа из базы.
func (m *Metrics) Source(cache string, d time.Duration) {
	m.srcDuration.WithLabelValues(cache).Observe(d.Seconds())
}

// Registry отдаёт реестр: тесты читают счётчики через prometheus/testutil.
func (m *Metrics) Registry() *prometheus.Registry { return m.reg }

// Handler - HTTP-обработчик /metrics для этого реестра.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}
