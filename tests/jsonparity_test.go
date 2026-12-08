package tests

import (
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
)

// jnum extracts a numeric value as float64 for comparison (JSON decode always produces float64).
func jnum(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	}
	return 0, false
}

// deepEqual compares two JSON trees (map/list/scalar). Floating-point tolerance is
// absolute tol (half-to-even rounding at boundaries may differ by 1 ulp).
func deepEqual(a, b any, tol float64, path string) []string {
	var diffs []string
	fail := func(format string, args ...any) {
		diffs = append(diffs, fmt.Sprintf("%s: %s", path, fmt.Sprintf(format, args...)))
	}
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			fail("kiểu khác: map vs %T", b)
			return diffs
		}
		keys := map[string]bool{}
		for k := range av {
			keys[k] = true
		}
		for k := range bv {
			keys[k] = true
		}
		var sorted []string
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			x, hasA := av[k]
			y, hasB := bv[k]
			if !hasA {
				fail("thiếu key %q ở phía trái", k)
				continue
			}
			if !hasB {
				fail("thiếu key %q ở phía phải", k)
				continue
			}
			diffs = append(diffs, deepEqual(x, y, tol, path+"."+k)...)
		}
	case []any:
		bv, ok := b.([]any)
		if !ok {
			fail("kiểu khác: list vs %T", b)
			return diffs
		}
		if len(av) != len(bv) {
			fail("độ dài list khác: %d vs %d", len(av), len(bv))
			return diffs
		}
		for i := range av {
			diffs = append(diffs, deepEqual(av[i], bv[i], tol,
				fmt.Sprintf("%s[%d]", path, i))...)
		}
	case nil:
		if b != nil {
			fail("nil vs %v", b)
		}
	case string:
		bv, ok := b.(string)
		if !ok || av != bv {
			fail("string khác: %q vs %v", av, b)
		}
	case bool:
		bv, ok := b.(bool)
		if !ok || av != bv {
			fail("bool khác: %v vs %v", av, b)
		}
	default:
		na, okA := jnum(av)
		nb, okB := jnum(b)
		if okA && okB {
			if math.IsNaN(na) && math.IsNaN(nb) {
				break
			}
			if math.Abs(na-nb) > tol {
				fail("số khác: %v vs %v (tol %v)", na, nb, tol)
			}
		} else if !reflect.DeepEqual(a, b) {
			fail("khác: %v vs %v", a, b)
		}
	}
	return diffs
}

// diffSummary joins diffs into a short string for test output.
func diffSummary(diffs []string) string {
	if len(diffs) > 12 {
		return strings.Join(diffs[:12], "\n") + fmt.Sprintf("\n... và %d diff nữa", len(diffs)-12)
	}
	return strings.Join(diffs, "\n")
}
