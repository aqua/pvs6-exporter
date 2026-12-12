package collector

import "sync"

// maxAbsorbedRegression is the largest backwards step (in exported units,
// watt-hours for inverter energy) that monotonic absorbs. An AC module that
// loses power forgets the energy produced since it last persisted its
// lifetime counter: 6.3 Wh was observed after a ~20 minute disconnection.
// Prometheus treats any decrease as a counter reset, so increase()/rate()
// would count the module's whole lifetime again (2.67 MWh in that case).
// Larger drops are passed through as genuine resets (e.g. a replaced or
// factory-reset module) rather than freezing the series.
const maxAbsorbedRegression = 1000

// monotonic holds cumulative series at their high-water mark across small
// regressions. It is safe for concurrent use (scrapes may overlap).
type monotonic struct {
	mu   sync.Mutex
	high map[string]float64
}

func newMonotonic() *monotonic { return &monotonic{high: map[string]float64{}} }

// apply returns the value to export for key given the device's current
// reading v.
func (m *monotonic) apply(key string, v float64) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, seen := m.high[key]
	if seen && v < h && h-v <= maxAbsorbedRegression {
		return h
	}
	m.high[key] = v
	return v
}
