package main

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

// snapshot - разобранный ответ GET /metrics.
type snapshot map[string]*dto.MetricFamily

// parseMetrics разбирает текстовый формат Prometheus.
func parseMetrics(r io.Reader) (snapshot, error) {
	p := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := p.TextToMetricFamilies(r)
	if err != nil {
		return nil, fmt.Errorf("разбор метрик: %w", err)
	}
	return snapshot(fams), nil
}

// scrape читает метрики по адресу host:port или полному URL (без пути добавляется /metrics).
func scrape(addr string) (snapshot, error) {
	url := addr
	if !strings.Contains(url, "://") {
		url = "http://" + url
	}
	if !strings.Contains(strings.TrimPrefix(strings.TrimPrefix(url, "http://"), "https://"), "/") {
		url += "/metrics"
	}
	cl := &http.Client{Timeout: 10 * time.Second}
	resp, err := cl.Get(url)
	if err != nil {
		return nil, fmt.Errorf("запрос метрик: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("запрос метрик: %s", resp.Status)
	}
	return parseMetrics(resp.Body)
}

// matches сообщает, что у метрики есть все метки из want с теми же значениями.
func matches(m *dto.Metric, want map[string]string) bool {
	for k, v := range want {
		found := false
		for _, l := range m.GetLabel() {
			if l.GetName() == k && l.GetValue() == v {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// counter - сумма значений счётчика по сериям с метками want; нет метрики - 0.
func (s snapshot) counter(name string, want map[string]string) float64 {
	var sum float64
	if f := s[name]; f != nil {
		for _, m := range f.GetMetric() {
			if matches(m, want) {
				sum += m.GetCounter().GetValue()
			}
		}
	}
	return sum
}

// hist - гистограмма: накопленные счётчики бакетов суммируются по сериям с метками want (границы у серий одни).
func (s snapshot) hist(name string, want map[string]string) hist {
	var h hist
	f := s[name]
	if f == nil {
		return h
	}
	for _, m := range f.GetMetric() {
		if !matches(m, want) {
			continue
		}
		hm := m.GetHistogram()
		h.count += hm.GetSampleCount()
		h.sum += hm.GetSampleSum()
		bs := hm.GetBucket()
		if h.bounds == nil {
			for _, b := range bs {
				h.bounds = append(h.bounds, b.GetUpperBound())
				h.cum = append(h.cum, 0)
			}
		}
		for i, b := range bs {
			if i < len(h.cum) {
				h.cum[i] += b.GetCumulativeCount()
			}
		}
	}
	return h
}

// hist - гистограмма Prometheus: bounds - верхние границы (секунды), cum - накопленные счётчики, count и sum - общие.
type hist struct {
	bounds []float64
	cum    []uint64
	count  uint64
	sum    float64
}

// sub - разность двух снимков одной гистограммы (после минус до): то, что набралось за прогон.
func (h hist) sub(before hist) hist {
	out := hist{bounds: h.bounds, cum: make([]uint64, len(h.cum)), count: h.count - before.count, sum: h.sum - before.sum}
	if before.count > h.count {
		out.count, out.sum = 0, 0
	}
	for i := range h.cum {
		out.cum[i] = h.cum[i]
		if i < len(before.cum) && before.cum[i] <= h.cum[i] {
			out.cum[i] -= before.cum[i]
		}
	}
	return out
}

// mean - среднее, секунды (sum/count); без наблюдений NaN.
func (h hist) mean() float64 {
	if h.count == 0 {
		return math.NaN()
	}
	return h.sum / float64(h.count)
}

// quantile - квантиль q (0..1) по бакетам с линейной интерполяцией внутри бакета, как histogram_quantile в Prometheus.
// Это оценка с точностью до ширины бакета; без наблюдений NaN. Если квантиль попал в бакет +Inf, возвращается его нижняя граница.
func (h hist) quantile(q float64) float64 {
	if h.count == 0 || len(h.bounds) == 0 {
		return math.NaN()
	}
	rank := q * float64(h.count)
	for i, c := range h.cum {
		if float64(c) < rank {
			continue
		}
		lower, prev := 0.0, 0.0
		if i > 0 {
			lower, prev = h.bounds[i-1], float64(h.cum[i-1])
		}
		upper := h.bounds[i]
		if math.IsInf(upper, 1) {
			return lower
		}
		if float64(c) == prev {
			return upper
		}
		return lower + (upper-lower)*(rank-prev)/(float64(c)-prev)
	}
	return h.bounds[len(h.bounds)-1]
}

// percentile - точный перцентиль p (0..1) по выборке длительностей (метод ближайшего ранга); пустая выборка - 0.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// sortedCopy - отсортированная копия выборки.
func sortedCopy(d []time.Duration) []time.Duration {
	c := append([]time.Duration(nil), d...)
	sort.Slice(c, func(i, j int) bool { return c[i] < c[j] })
	return c
}
