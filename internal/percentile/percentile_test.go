package percentile

import (
	"math"
	"testing"
)

func TestLegacyEmpty(t *testing.T) {
	if !math.IsNaN(Legacy(nil, 95)) {
		t.Fatal("dãy rỗng phải trả NaN")
	}
}

func TestLegacySingle(t *testing.T) {
	if got := Legacy([]float64{42}, 95); got != 42 {
		t.Fatalf("n=1 phải trả chính phần tử, nhận %v", got)
	}
}

// Cross-check against commons-math3 LEGACY: pos = p/100*(n+1), linear interpolation.
func TestLegacyInterpolation(t *testing.T) {
	sorted := []float64{10, 20, 30, 40, 50}
	// p50: pos = 0.5*6 = 3 -> sorted[2] = 30
	if got := Legacy(sorted, 50); got != 30 {
		t.Fatalf("p50 = %v, kỳ vọng 30", got)
	}
	// p90: pos = 0.9*6 = 5.4 -> 50 + 0.4*(50-50) = 50? pos >= n? n=5, pos=5.4 >= 5 -> max
	if got := Legacy(sorted, 90); got != 50 {
		t.Fatalf("p90 = %v, kỳ vọng 50 (pos>=n -> max)", got)
	}
	// p25: pos = 1.5 -> 10 + 0.5*(20-10) = 15
	if got := Legacy(sorted, 25); got != 15 {
		t.Fatalf("p25 = %v, kỳ vọng 15", got)
	}
	// p10: pos = 0.6 <= 1 -> min
	if got := Legacy(sorted, 10); got != 10 {
		t.Fatalf("p10 = %v, kỳ vọng 10", got)
	}
}

func TestLegacyRange(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("p=0 phải panic/lỗi")
		}
	}()
	Legacy([]float64{1, 2}, 0)
}

func TestPercentilesKeys(t *testing.T) {
	out := Many([]float64{5, 1, 3, 2, 4}, []float64{90, 95.5})
	if _, ok := out["p90"]; !ok {
		t.Fatal("thiếu key p90")
	}
	if _, ok := out["p95.5"]; !ok {
		t.Fatal("thiếu key p95.5")
	}
}

// --- Port of tests/test_percentile.py --------------------------------------
// Expected values captured from Java running commons-math3 3.6.1 (used by JMeter 5.6.3).

func TestMatchesCommonsMath3Legacy(t *testing.T) {
	for _, tc := range []struct {
		values []float64
		want   map[float64]float64
	}{
		{[]float64{1, 2, 3, 5, 7, 8, 10, 15, 20, 23},
			map[float64]float64{50: 7.5, 90: 22.700000000000003, 95: 23.0, 99: 23.0}},
		{[]float64{10, 20, 30, 50, 80, 120, 200, 500, 800, 900},
			map[float64]float64{50: 100.0, 90: 890.0, 95: 900.0, 99: 900.0}},
		{[]float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
			map[float64]float64{5: 1.0, 50: 5.5, 90: 9.9, 95: 10.0, 100: 10.0}},
		{[]float64{10, 20, 30, 40},
			map[float64]float64{50: 25.0, 90: 40.0, 95: 40.0}},
	} {
		for p, w := range tc.want {
			if got := Legacy(tc.values, p); math.Abs(got-w) > 1e-9 {
				t.Errorf("values=%v p%g: got %v, want %v", tc.values, p, got, w)
			}
		}
	}
}

func TestSingleValueBothPercentiles(t *testing.T) {
	if got := Legacy([]float64{42}, 50); got != 42 {
		t.Fatalf("p50 = %v", got)
	}
}

func TestPosBelowOneReturnsMin(t *testing.T) {
	// n=10, p=5 -> pos = 0.55 < 1 -> min
	if got := Legacy([]float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 5); got != 1 {
		t.Fatalf("got %v, want 1", got)
	}
}

func TestPosAtOrAboveNReturnsMax(t *testing.T) {
	vals := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if got := Legacy(vals, 95); got != 10 {
		t.Fatalf("p95 = %v, want 10", got)
	}
	if got := Legacy(vals, 100); got != 10 {
		t.Fatalf("p100 = %v, want 10", got)
	}
}

func TestDomainIsExclusiveZero(t *testing.T) {
	for _, p := range []float64{0, 100.1, -1} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("p=%v phải panic", p)
				}
			}()
			Legacy([]float64{1, 2, 3}, p)
		}()
	}
}

func TestInterpolationIsLinearBetweenNeighbours(t *testing.T) {
	// n=4, p=50 -> pos = 2.5 -> midpoint between sorted[1]=20 and sorted[2]=30 -> 25
	if got := Legacy([]float64{10, 20, 30, 40}, 50); got != 25 {
		t.Fatalf("got %v, want 25", got)
	}
}

func TestPercentilesHelperSortsInput(t *testing.T) {
	out := Many([]float64{23, 1, 20, 3, 15, 2, 10, 5, 8, 7}, []float64{50, 90, 95})
	if math.Abs(out["p50"]-7.5) > 1e-9 {
		t.Fatalf("p50 = %v, want 7.5", out["p50"])
	}
	if math.Abs(out["p90"]-22.7) > 1e-9 {
		t.Fatalf("p90 = %v, want 22.7", out["p90"])
	}
	if math.Abs(out["p95"]-23.0) > 1e-9 {
		t.Fatalf("p95 = %v, want 23", out["p95"])
	}
}

func TestKeyFormatHasNoTrailingZero(t *testing.T) {
	out := Many([]float64{1, 2, 3, 4}, []float64{99.9})
	if _, ok := out["p99.9"]; !ok {
		t.Fatalf("thiếu key p99.9: %v", out)
	}
}
