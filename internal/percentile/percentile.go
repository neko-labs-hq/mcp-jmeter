// Package percentile implements commons-math3 LEGACY percentile estimation,
// matching the JMeter 5.6.3 HTML dashboard.
//
//	pos = p / 100 * (n + 1)
//	pos <= 1        -> min
//	pos >= n        -> max
//	otherwise       -> linear interpolation between sorted[floor(pos)-1] and sorted[floor(pos)]
package percentile

import (
	"fmt"
	"math"
	"sort"
	"strconv"
)

// DefaultStatisticWindow is the default sliding window of the report generator
// (bin/user.properties: jmeter.reportgenerator.statistic_window = 20000).
const DefaultStatisticWindow = 20000

// DefaultPercentiles matches DEFAULT_PERCENTILES in percentile.py: (50, 90, 95, 99).
var DefaultPercentiles = []float64{50.0, 90.0, 95.0, 99.0}

// Legacy computes percentile p (0 < p <= 100) on a slice sorted in ascending order.
// Returns NaN for an empty slice, matching commons-math3.
func Legacy(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return math.NaN()
	}
	if !(p > 0 && p <= 100) {
		panic(fmt.Sprintf("quantile phải thuộc (0, 100], nhận %v", p))
	}
	if n == 1 {
		return sorted[0]
	}
	pos := p / 100.0 * float64(n+1)
	if pos < 1 {
		return sorted[0]
	}
	if pos >= float64(n) {
		return sorted[n-1]
	}
	lowerIndex := int(math.Floor(pos))
	d := pos - float64(lowerIndex)
	lower := sorted[lowerIndex-1]
	upper := sorted[lowerIndex]
	return lower + d*(upper-lower)
}

// SafeLegacy behaves like Legacy but returns an error instead of panicking for p outside (0, 100].
func SafeLegacy(sorted []float64, p float64) (float64, error) {
	if !(p > 0 && p <= 100) {
		return math.NaN(), fmt.Errorf("quantile phải thuộc (0, 100], nhận %v", p)
	}
	if len(sorted) == 0 {
		return math.NaN(), nil
	}
	return Legacy(sorted, p), nil
}

// Fmt formats the pXX key name matching Python's _fmt.
func Fmt(p float64) string {
	if p == math.Trunc(p) {
		return strconv.FormatInt(int64(p), 10)
	}
	return strconv.FormatFloat(p, 'g', -1, 64)
}

// Many computes multiple percentiles in a single sort. Keys are formatted as "pXX".
func Many(values []float64, ps []float64) map[string]float64 {
	ordered := append([]float64(nil), values...)
	sort.Float64s(ordered)
	out := make(map[string]float64, len(ps))
	for _, p := range ps {
		out["p"+Fmt(p)] = Legacy(ordered, p)
	}
	return out
}
