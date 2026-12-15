package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
)

func TestCountersViaTestutil(t *testing.T) {
	m := New()
	m.Read("report", "miss")
	m.Read("report", "hit")
	m.Read("report", "hit")
	m.Write("report", "ok")
	m.InvalidationError()
	m.RevisionReadError()

	assert.EqualValues(t, 1, testutil.ToFloat64(m.reads.WithLabelValues("report", "miss")))
	assert.EqualValues(t, 2, testutil.ToFloat64(m.reads.WithLabelValues("report", "hit")))
	assert.EqualValues(t, 0, testutil.ToFloat64(m.reads.WithLabelValues("budgets", "hit")))
	assert.EqualValues(t, 1, testutil.ToFloat64(m.writes.WithLabelValues("report", "ok")))
	assert.EqualValues(t, 1, testutil.ToFloat64(m.invalidations))
	assert.EqualValues(t, 1, testutil.ToFloat64(m.revisionErrors))
	// 2 вида кеша * (4 результата чтения + 3 результата записи) - все серии созданы заранее
	assert.Equal(t, 8, testutil.CollectAndCount(m.reads))
	assert.Equal(t, 6, testutil.CollectAndCount(m.writes))
}

func TestRegistriesAreIndependent(t *testing.T) {
	a, b := New(), New()
	a.Read("report", "hit")
	assert.EqualValues(t, 0, testutil.ToFloat64(b.reads.WithLabelValues("report", "hit")))
}
