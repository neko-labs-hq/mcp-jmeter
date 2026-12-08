package throughput

// Tests comparing Throughput Shaping Timer and Open Model arrival schedules
// against sample-start timestamps in JTL files.

import (
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

const baseMs = 1_800_000_000_000

func strPtr(s string) *string { return &s }

func tstTimer(steps ...[3]float64) *jmx.TimerSpec {
	var ss []*jmx.ThroughputShapingStep
	for _, s := range steps {
		ss = append(ss, &jmx.ThroughputShapingStep{
			StartRps: s[0], EndRps: s[1], DurationSec: int64(s[2])})
	}
	return &jmx.TimerSpec{Kind: "throughput_shaping", ThroughputShapingSteps: ss}
}

func writePlan(t *testing.T, path string, o *jmx.BuildTestPlanOptions) string {
	t.Helper()
	xml, err := jmx.BuildTestPlan(o)
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	if err := os.WriteFile(path, []byte(xml), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// planJMX builds a test plan JMX fixture with optional TST timers.
func planJMX(t *testing.T, dir string, steps [][3]float64, timerCount int,
	txnName *string, txnParent bool, reqNames []string) string {
	t.Helper()
	var timers []*jmx.TimerSpec
	for i := 0; i < timerCount; i++ {
		timers = append(timers, tstTimer(toSteps(steps)...))
	}
	var reqs []*jmx.HttpRequest
	for _, n := range reqNames {
		reqs = append(reqs, &jmx.HttpRequest{Name: n, Path: "/", Method: "GET"})
	}
	return writePlan(t, filepath.Join(dir, "plan.jmx"), &jmx.BuildTestPlanOptions{
		PlanName: "T", Host: "example.test", Protocol: "http",
		ThreadGroups:      []*jmx.ThreadGroupSpec{{NumThreads: 10, RampTimeSec: 1}},
		Requests:          reqs,
		Timers:            timers,
		TransactionName:   txnName,
		TransactionParent: txnParent,
	})
}

func toSteps(in [][3]float64) [][3]float64 { return in }

// openPlanJMX builds an Open Model Thread Group JMX fixture with the first
// request acting as the arrival marker sampler.
func openPlanJMX(t *testing.T, dir, schedule string, reqNames []string,
	logic []*jmx.LogicControllerSpec, txnName *string) string {
	t.Helper()
	var reqs []*jmx.HttpRequest
	for _, n := range reqNames {
		reqs = append(reqs, &jmx.HttpRequest{Name: n, Path: "/", Method: "GET"})
	}
	return writePlan(t, filepath.Join(dir, "open-plan.jmx"), &jmx.BuildTestPlanOptions{
		PlanName: "Open", Host: "example.test", Protocol: "http",
		Requests: reqs,
		OpenModelGroups: []*jmx.OpenModelThreadGroupSpec{
			{Schedule: schedule, OnSampleError: "continue"},
		},
		Parameterize:     false,
		LogicControllers: logic,
		TransactionName:  txnName,
	})
}

type jtlRow struct {
	tsMs    int64
	label   string
	success bool
}

func spread(startMs, durMs int64, count int, label string, success bool) []jtlRow {
	var rows []jtlRow
	for i := 0; i < count; i++ {
		rows = append(rows, jtlRow{
			tsMs:    startMs + int64(i)*durMs/int64(count),
			label:   label,
			success: success,
		})
	}
	return rows
}

func writeJTL(t *testing.T, dir, name string, rows []jtlRow) string {
	t.Helper()
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].tsMs != rows[j].tsMs {
			return rows[i].tsMs < rows[j].tsMs
		}
		return rows[i].label < rows[j].label
	})
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := csv.NewWriter(f)
	w.Write([]string{"timeStamp", "elapsed", "label", "responseCode", "success",
		"Latency", "Connect", "allThreads", "grpThreads", "bytes",
		"sentBytes", "failureMessage", "threadName"})
	for _, r := range rows {
		succ := "false"
		fm := "assertion failed"
		if r.success {
			succ = "true"
			fm = ""
		}
		w.Write([]string{strconv.FormatInt(r.tsMs, 10), "10", r.label, "200",
			succ, "8", "2", "10", "10", "100", "20", fm, "TG 1-1"})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatal(err)
	}
	return path
}

func check(t *testing.T, jmxPath, jtlPath string, bucketSec int64,
	tolerancePct float64, marker *string) (map[string]any, error) {
	t.Helper()
	return CheckFiles(jmxPath, jtlPath, bucketSec, tolerancePct, marker)
}

func mustCheck(t *testing.T, jmxPath, jtlPath string, bucketSec int64,
	tolerancePct float64, marker *string) map[string]any {
	t.Helper()
	res, err := check(t, jmxPath, jtlPath, bucketSec, tolerancePct, marker)
	if err != nil {
		t.Fatalf("CheckFiles lỗi: %v", err)
	}
	return res
}

func f64(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	case int:
		return float64(n)
	}
	panic(fmt.Sprintf("không phải số: %T %v", v, v))
}

func i64(v any) int64 { return int64(f64(v)) }

// markerLabel extracts the *string arrivalMarkerLabel from the result map.
func markerLabel(res map[string]any) string {
	if p, ok := res["arrivalMarkerLabel"].(*string); ok && p != nil {
		return *p
	}
	return ""
}

func rowMaps(v any) []map[string]any {
	switch rows := v.(type) {
	case []map[string]any:
		return rows
	case []any:
		var out []map[string]any
		for _, r := range rows {
			out = append(out, r.(map[string]any))
		}
		return out
	}
	return nil
}

func buckets(res map[string]any) []map[string]any { return rowMaps(res["buckets"]) }

func phases(res map[string]any) []map[string]any { return rowMaps(res["phases"]) }

func reqCounts(rows []map[string]any, key string) []int64 {
	var out []int64
	for _, r := range rows {
		out = append(out, i64(r[key]))
	}
	return out
}

func reqRps(rows []map[string]any) []float64 {
	var out []float64
	for _, r := range rows {
		out = append(out, f64(r["requestedRps"]))
	}
	return out
}

func TestConstantProfilePassesWithExactSampleStarts(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{10, 10, 20}}, 1, nil, false, []string{"GET /"})
	rows := append(spread(baseMs, 10_000, 100, "GET /", true),
		spread(baseMs+10_000, 10_000, 100, "GET /", true)...)
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 10, 10, nil)

	if res["ok"] != true || res["passed"] != true {
		t.Fatalf("kỳ vọng pass: %v", res)
	}
	if i64(res["requestedCount"]) != 200 || i64(res["achievedCount"]) != 200 {
		t.Fatalf("count sai: %v", res)
	}
	if i64(res["failedBucketCount"]) != 0 {
		t.Fatalf("failedBucketCount=%v", res["failedBucketCount"])
	}
	bs := buckets(res)
	if got := reqCounts(bs, "requestedCount"); fmt.Sprint(got) != "[100 100]" {
		t.Fatalf("requestedCount buckets=%v", got)
	}
	if got := reqCounts(bs, "achievedCount"); fmt.Sprint(got) != "[100 100]" {
		t.Fatalf("achievedCount buckets=%v", got)
	}
}

func TestLinearRampUsesExactIntegral(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{0, 20, 20}}, 1, nil, false, []string{"GET /"})
	rows := append(spread(baseMs, 10_000, 50, "GET /", true),
		spread(baseMs+10_000, 10_000, 150, "GET /", true)...)
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 10, 10, nil)

	if res["passed"] != true {
		t.Fatalf("kỳ vọng pass: %v", res)
	}
	bs := buckets(res)
	if got := reqCounts(bs, "requestedCount"); fmt.Sprint(got) != "[50 150]" {
		t.Fatalf("requestedCount=%v", got)
	}
	if got := reqRps(bs); fmt.Sprint(got) != "[5 15]" {
		t.Fatalf("requestedRps=%v", got)
	}
}

func TestPhaseBoundarySplitsLargerFixedBucket(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{10, 10, 5}, {20, 20, 5}}, 1, nil, false, []string{"GET /"})
	rows := append(spread(baseMs, 5_000, 50, "GET /", true),
		spread(baseMs+5_000, 5_000, 100, "GET /", true)...)
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 10, 10, nil)

	if i64(res["bucketCount"]) != 2 {
		t.Fatalf("bucketCount=%v", res["bucketCount"])
	}
	bs := buckets(res)
	for i, want := range [][2]int64{{0, 5}, {5, 10}} {
		if i64(bs[i]["startSec"]) != want[0] || i64(bs[i]["endSec"]) != want[1] {
			t.Fatalf("bucket %d = %v-%v, muốn %v", i, bs[i]["startSec"], bs[i]["endSec"], want)
		}
	}
	if got := reqCounts(phases(res), "requestedCount"); fmt.Sprint(got) != "[50 100]" {
		t.Fatalf("phase requestedCount=%v", got)
	}
}

func TestUnderDeliveredAndEmptyBucketFails(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{10, 10, 20}}, 1, nil, false, []string{"GET /"})
	rows := spread(baseMs, 10_000, 100, "GET /", true) // bucket 2 empty
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 10, 10, nil)

	if res["passed"] != false {
		t.Fatalf("kỳ vọng fail: %v", res)
	}
	if i64(res["failedBucketCount"]) != 1 {
		t.Fatalf("failedBucketCount=%v", res["failedBucketCount"])
	}
	bs := buckets(res)
	if i64(bs[1]["achievedCount"]) != 0 || bs[1]["passed"] != false {
		t.Fatalf("bucket[1]=%v", bs[1])
	}
}

func TestAggregateConformancePreventsOneSampleFloorFalsePass(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 100}}, 1, nil, false, []string{"GET /"})
	rows := []jtlRow{{tsMs: baseMs, label: "GET /", success: true}}
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 1, 10, nil)

	if i64(res["failedBucketCount"]) != 0 || i64(res["failedPhaseCount"]) != 1 {
		t.Fatalf("counts sai: %v", res)
	}
	if res["overallPassed"] != false || res["passed"] != false {
		t.Fatalf("kỳ vọng fail tổng: %v", res)
	}
}

func TestFailedHTTPSamplesStillCountAsStarts(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{2, 2, 10}}, 1, nil, false, []string{"GET /"})
	rows := spread(baseMs, 10_000, 19, "GET /", true)
	rows = append(rows, jtlRow{tsMs: baseMs + 9_999, label: "GET /", success: false})
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 10, 10, nil)

	if i64(res["achievedCount"]) != 20 || i64(res["failedSampleStarts"]) != 1 {
		t.Fatalf("counts sai: %v", res)
	}
	if res["passed"] != true {
		t.Fatalf("kỳ vọng pass: %v", res)
	}
}

func TestTransactionSyntheticRowsAreIgnored(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{2, 2, 10}}, 1,
		strPtr("Checkout"), false, []string{"GET /"})
	rows := append(spread(baseMs, 10_000, 20, "GET /", true),
		spread(baseMs, 10_000, 5, "Checkout", true)...)
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 10, 10, nil)

	if i64(res["achievedCount"]) != 20 || i64(res["ignoredJtlSamples"]) != 5 {
		t.Fatalf("counts sai: %v", res)
	}
}

func TestTransactionAndSamplerNameCollisionIsRejected(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 10}}, 1,
		strPtr("Same"), false, []string{"Same"})
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "Same", success: true}})
	_, err := check(t, jmxPath, jtl, 10, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "trùng tên") {
		t.Fatalf("err=%v, muốn chứa 'trùng tên'", err)
	}
}

func TestTransactionParentModeIsRejected(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 10}}, 1,
		strPtr("Checkout"), true, []string{"GET /"})
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "GET /", success: true}})
	_, err := check(t, jmxPath, jtl, 10, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "parent=true") {
		t.Fatalf("err=%v, muốn chứa 'parent=true'", err)
	}
}

func mutateJMX(t *testing.T, path string, fn func(root *xmlutil.Elem)) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	fn(root)
	if err := os.WriteFile(path, []byte(xmlutil.Pretty(root)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func tstElements(root *xmlutil.Elem) []*xmlutil.Elem {
	var out []*xmlutil.Elem
	var walk func(e *xmlutil.Elem)
	walk = func(e *xmlutil.Elem) {
		if IsTstElement(e) {
			out = append(out, e)
		}
		for _, c := range e.Children {
			walk(c)
		}
	}
	walk(root)
	return out
}

func TestNonHTTPSamplerAtTestPlanScopeIsRejected(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 10}}, 1, nil, false, []string{"GET /"})
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "GET /", success: true}})

	mutateJMX(t, jmxPath, func(root *xmlutil.Elem) {
		// Find the hashTree containing HTTPSamplerProxy and append JSR223Sampler + hashTree.
		var host *xmlutil.Elem
		var walk func(e *xmlutil.Elem)
		walk = func(e *xmlutil.Elem) {
			if host != nil {
				return
			}
			if e.Local() == "hashTree" {
				for _, c := range e.Children {
					if c.Get("testclass") == "HTTPSamplerProxy" {
						host = e
						return
					}
				}
			}
			for _, c := range e.Children {
				walk(c)
			}
		}
		walk(root)
		if host == nil {
			t.Fatal("không tìm thấy hashTree chứa sampler")
		}
		s := xmlutil.New("JSR223Sampler",
			xmlutil.Attr{Name: "guiclass", Value: "TestBeanGUI"},
			xmlutil.Attr{Name: "testclass", Value: "JSR223Sampler"},
			xmlutil.Attr{Name: "testname", Value: "Script sample"},
			xmlutil.Attr{Name: "enabled", Value: "true"})
		host.Append(s)
		host.Append(xmlutil.New("hashTree"))
	})

	_, err := check(t, jmxPath, jtl, 10, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP-only") {
		t.Fatalf("err=%v, muốn chứa 'HTTP-only'", err)
	}
}

func TestLeadingZeroRatePhaseIsRejectedAsUnalignable(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{0, 0, 10}, {1, 1, 10}}, 1, nil, false, []string{"GET /"})
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "GET /", success: true}})
	_, err := check(t, jmxPath, jtl, 10, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "testStarted") {
		t.Fatalf("err=%v, muốn chứa 'testStarted'", err)
	}
}

func TestNoTimerAndMultipleTimersAreRejected(t *testing.T) {
	dir := t.TempDir()
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "GET /", success: true}})

	noTimer := planJMX(t, dir, nil, 0, nil, false, []string{"GET /"})
	_, err := check(t, noTimer, jtl, 10, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "không có") {
		t.Fatalf("no-timer err=%v, muốn chứa 'không có'", err)
	}

	// BuildTestPlan rejects two rate timers at build time; duplicate the timer
	// via XML mutation to simulate a hand-crafted JMX.
	twoTimers := planJMX(t, dir, [][3]float64{{10, 10, 20}}, 1, nil, false, []string{"GET /"})
	mutateJMX(t, twoTimers, func(root *xmlutil.Elem) {
		tsts := tstElements(root)
		if len(tsts) != 1 {
			t.Fatalf("tìm thấy %d TST, muốn 1", len(tsts))
		}
		timer := tsts[0]
		parent := timer.Parent
		if parent == nil || parent.Local() != "hashTree" {
			t.Fatal("TST không nằm trong hashTree")
		}
		idx := timer.Index()
		clone := xmlutil.SortedCopy(timer)
		ht := xmlutil.New("hashTree")
		clone.Parent, ht.Parent = parent, parent
		kids := append([]*xmlutil.Elem{}, parent.Children[:idx+2]...)
		kids = append(kids, clone, ht)
		kids = append(kids, parent.Children[idx+2:]...)
		parent.Children = kids
	})
	_, err = check(t, twoTimers, jtl, 10, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "có 2") {
		t.Fatalf("two-timer err=%v, muốn chứa 'có 2'", err)
	}
}

func TestDisabledTimerIsNotUsed(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 10}}, 1, nil, false, []string{"GET /"})
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "GET /", success: true}})

	mutateJMX(t, jmxPath, func(root *xmlutil.Elem) {
		tsts := tstElements(root)
		if len(tsts) == 0 {
			t.Fatal("không tìm thấy TST")
		}
		tsts[0].Set("enabled", "false")
	})
	_, err := check(t, jmxPath, jtl, 10, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "không có") {
		t.Fatalf("err=%v, muốn chứa 'không có'", err)
	}
}

func TestSamplesAfterProfileAreReportedNotCounted(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 10}}, 1, nil, false, []string{"GET /"})
	rows := append(spread(baseMs, 10_000, 10, "GET /", true),
		jtlRow{tsMs: baseMs + 10_000, label: "GET /", success: true})
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 10, 10, nil)

	if i64(res["achievedCount"]) != 10 || i64(res["samplesAfterProfile"]) != 1 {
		t.Fatalf("counts sai: %v", res)
	}
	if res["postProfilePassed"] != false || res["passed"] != false {
		t.Fatalf("kỳ vọng fail: %v", res)
	}
}

func TestInvalidOptionsAreRejected(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 10}}, 1, nil, false, []string{"GET /"})
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "GET /", success: true}})

	for _, tc := range []struct {
		bucket int64
		tol    float64
		part   string
	}{
		{0, 10, "bucket_sec"},
		{10, -1, "tolerance_pct"},
		{10, math.NaN(), "tolerance_pct"},
		{10, math.Inf(1), "tolerance_pct"},
	} {
		_, err := check(t, jmxPath, jtl, tc.bucket, tc.tol, nil)
		if err == nil || !strings.Contains(err.Error(), tc.part) {
			t.Fatalf("bucket=%d tol=%v err=%v, muốn chứa %q", tc.bucket, tc.tol, err, tc.part)
		}
	}
}

func TestBucketOutputIsBoundedBeforeAllocatingBoundaries(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 10_000_000_000}}, 1, nil, false, []string{"GET /"})
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "GET /", success: true}})
	_, err := check(t, jmxPath, jtl, 1, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "vượt giới hạn") {
		t.Fatalf("err=%v, muốn chứa 'vượt giới hạn'", err)
	}
}

func TestNonFiniteRequestedCountIsRejected(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 10}}, 1, nil, false, []string{"GET /"})
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "GET /", success: true}})

	// BuildTestPlan rejects non-finite RPS values; mutate XML directly to
	// simulate a hand-crafted JMX with invalid values.
	mutateJMX(t, jmxPath, func(root *xmlutil.Elem) {
		tsts := tstElements(root)
		if len(tsts) == 0 {
			t.Fatal("không tìm thấy TST")
		}
		prof := tsts[0].Find("collectionProp[@name='load_profile']")
		if prof == nil {
			t.Fatal("thiếu load_profile")
		}
		for _, row := range prof.FindAll("collectionProp") {
			props := row.FindAll("stringProp")
			if len(props) >= 2 {
				props[0].Text = "1e+308"
				props[1].Text = "1e+308"
			}
		}
	})
	_, err := check(t, jmxPath, jtl, 10, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "không hữu hạn") {
		t.Fatalf("err=%v, muốn chứa 'không hữu hạn'", err)
	}
}

func TestMalformedMandatoryJTLRowIsNotSilentlyDropped(t *testing.T) {
	dir := t.TempDir()
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 10}}, 1, nil, false, []string{"GET /"})
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "GET /", success: true}})
	f, err := os.OpenFile(jtl, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("not-a-time,10,GET /,200,true,8,2,1,1,10,2,,TG 1-1\n")
	f.Close()

	_, err = check(t, jmxPath, jtl, 10, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "timeStamp") {
		t.Fatalf("err=%v, muốn chứa 'timeStamp'", err)
	}
}

func TestCSVSamplerLabelWhitespaceIsPreserved(t *testing.T) {
	dir := t.TempDir()
	label := "  GET /  "
	jmxPath := planJMX(t, dir, [][3]float64{{1, 1, 1}}, 1, nil, false, []string{label})
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl",
		[]jtlRow{{tsMs: baseMs, label: label, success: true}}), 1, 10, nil)

	if got := fmt.Sprint(res["matchedLabels"]); got != fmt.Sprint([]string{label}) {
		t.Fatalf("matchedLabels=%v", res["matchedLabels"])
	}
	if res["passed"] != true {
		t.Fatalf("kỳ vọng pass: %v", res)
	}
}

// --- Open Model ---

func TestOpenModelCountsOnlyIterationMarkerNotEveryFlowSampler(t *testing.T) {
	dir := t.TempDir()
	jmxPath := openPlanJMX(t, dir,
		"rate(2/sec) even_arrivals(3 sec) rate(2/sec)",
		[]string{"ARRIVAL", "STEP 2"}, nil, nil)
	rows := append(spread(baseMs, 3_000, 6, "ARRIVAL", true),
		spread(baseMs+10, 3_000, 6, "STEP 2", true)...)
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 1, 0, strPtr("ARRIVAL"))

	if res["ok"] != true || res["passed"] != true {
		t.Fatalf("kỳ vọng pass: %v", res)
	}
	if res["targetUnit"] != "iteration arrivals per second" ||
		markerLabel(res) != "ARRIVAL" {
		t.Fatalf("metadata sai: %v", res)
	}
	if i64(res["requestedCount"]) != 6 || i64(res["achievedCount"]) != 6 {
		t.Fatalf("counts sai: %v", res)
	}
	if i64(res["ignoredJtlSamples"]) != 6 {
		t.Fatalf("ignoredJtlSamples=%v", res["ignoredJtlSamples"])
	}
	if strings.Contains(fmt.Sprint(res["notes"]), "jpgc-tst") {
		t.Fatalf("notes không được chứa jpgc-tst: %v", res["notes"])
	}
}

func TestOpenModelRampUsesExplicitEndRateIntegral(t *testing.T) {
	dir := t.TempDir()
	jmxPath := openPlanJMX(t, dir,
		"rate(0/sec) even_arrivals(2 sec) rate(2/sec) even_arrivals(1 sec) rate(2/sec)",
		[]string{"ARRIVAL"}, nil, nil)
	rows := spread(baseMs, 3_000, 4, "ARRIVAL", true)
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 1, 100, strPtr("ARRIVAL"))

	if i64(res["requestedCount"]) != 4 {
		t.Fatalf("requestedCount=%v", res["requestedCount"])
	}
	ps := phases(res)
	if got := reqCounts(ps, "requestedCount"); fmt.Sprint(got) != "[2 2]" {
		t.Fatalf("phase requestedCount=%v", got)
	}
	sch := rowMaps(res["schedule"])
	if len(sch) < 1 {
		t.Fatalf("schedule rỗng: %v", res["schedule"])
	}
	first := sch[0]
	if f64(first["startRps"]) != 0 || f64(first["endRps"]) != 2 {
		t.Fatalf("schedule[0]=%v", first)
	}
}

func TestOpenModelSubsecondPauseCreatesEmptyBucket(t *testing.T) {
	dir := t.TempDir()
	jmxPath := openPlanJMX(t, dir,
		"rate(2/sec) even_arrivals(1 sec) rate(2/sec) pause(500 ms) even_arrivals(1 sec) rate(2/sec)",
		[]string{"ARRIVAL"}, nil, nil)
	rows := []jtlRow{
		{tsMs: baseMs, label: "ARRIVAL", success: true},
		{tsMs: baseMs + 500, label: "ARRIVAL", success: true},
		{tsMs: baseMs + 1_500, label: "ARRIVAL", success: true},
		{tsMs: baseMs + 2_000, label: "ARRIVAL", success: true},
	}
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 1, 0, strPtr("ARRIVAL"))

	if res["passed"] != true {
		t.Fatalf("kỳ vọng pass: %v", res)
	}
	bs := buckets(res)
	var spans [][2]float64
	var reqs []int64
	for _, b := range bs {
		spans = append(spans, [2]float64{f64(b["startSec"]), f64(b["endSec"])})
		reqs = append(reqs, i64(b["requestedCount"]))
	}
	wantSpans := [][2]float64{{0, 1}, {1, 1.5}, {1.5, 2}, {2, 2.5}}
	if fmt.Sprint(spans) != fmt.Sprint(wantSpans) {
		t.Fatalf("bucket spans=%v, muốn %v", spans, wantSpans)
	}
	if fmt.Sprint(reqs) != "[2 0 1 1]" {
		t.Fatalf("requestedCount=%v", reqs)
	}
	var ach []int64
	for _, b := range bs {
		ach = append(ach, i64(b["achievedCount"]))
	}
	if fmt.Sprint(ach) != "[2 0 1 1]" {
		t.Fatalf("achievedCount=%v", ach)
	}
}

func TestFailedOpenModelMarkerStillCountsAsArrival(t *testing.T) {
	dir := t.TempDir()
	jmxPath := openPlanJMX(t, dir,
		"rate(2/sec) even_arrivals(1 sec) rate(2/sec)",
		[]string{"ARRIVAL"}, nil, nil)
	rows := []jtlRow{
		{tsMs: baseMs, label: "ARRIVAL", success: true},
		{tsMs: baseMs + 500, label: "ARRIVAL", success: false},
	}
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 1, 0, strPtr("ARRIVAL"))

	if res["passed"] != true || i64(res["achievedCount"]) != 2 ||
		i64(res["failedSampleStarts"]) != 1 {
		t.Fatalf("kết quả sai: %v", res)
	}
}

func TestOpenModelRequiresExactMarkerLabel(t *testing.T) {
	dir := t.TempDir()
	jmxPath := openPlanJMX(t, dir, "rate(2/sec) even_arrivals(3 sec) rate(2/sec)",
		[]string{"ARRIVAL"}, nil, nil)
	jtl := writeJTL(t, dir, "r.jtl", spread(baseMs, 3_000, 6, "ARRIVAL", true))

	for _, marker := range []string{"arrival", " ARRIVAL "} {
		_, err := check(t, jmxPath, jtl, 10, 10, strPtr(marker))
		if err == nil || !strings.Contains(err.Error(), "arrival_marker_label") {
			t.Fatalf("marker=%q err=%v, muốn chứa 'arrival_marker_label'", marker, err)
		}
	}
}

func TestOpenModelPreservesMarkerWhitespace(t *testing.T) {
	dir := t.TempDir()
	jmxPath := openPlanJMX(t, dir, "rate(2/sec) even_arrivals(3 sec) rate(2/sec)",
		[]string{" ARRIVAL "}, nil, nil)
	jtl := writeJTL(t, dir, "r.jtl", spread(baseMs, 3_000, 6, " ARRIVAL ", true))
	res := mustCheck(t, jmxPath, jtl, 10, 10, strPtr(" ARRIVAL "))

	if markerLabel(res) != " ARRIVAL " || i64(res["achievedCount"]) != 6 {
		t.Fatalf("kết quả sai: %v", res)
	}
}

func TestOpenModelRejectsDuplicateOrNonFirstMarker(t *testing.T) {
	dir := t.TempDir()
	jtl := writeJTL(t, dir, "r.jtl", spread(baseMs, 3_000, 6, "ARRIVAL", true))

	dup := openPlanJMX(t, dir, "rate(2/sec) even_arrivals(3 sec) rate(2/sec)",
		[]string{"ARRIVAL", "ARRIVAL"}, nil, nil)
	_, err := check(t, dup, jtl, 10, 10, strPtr("ARRIVAL"))
	if err == nil || !strings.Contains(err.Error(), "khớp 2") {
		t.Fatalf("dup err=%v, muốn chứa 'khớp 2'", err)
	}

	nonFirst := openPlanJMX(t, dir, "rate(2/sec) even_arrivals(3 sec) rate(2/sec)",
		[]string{"STEP 1", "ARRIVAL"}, nil, nil)
	_, err = check(t, nonFirst, jtl, 10, 10, strPtr("ARRIVAL"))
	if err == nil || !strings.Contains(err.Error(), "sampler đầu tiên") {
		t.Fatalf("non-first err=%v, muốn chứa 'sampler đầu tiên'", err)
	}
}

func TestOpenModelRejectsMarkerUnderDynamicController(t *testing.T) {
	dir := t.TempDir()
	cond := "true"
	ctrl := &jmx.LogicControllerSpec{
		Kind: "if", Condition: &cond,
		Requests: []*jmx.HttpRequest{{Name: "ARRIVAL", Path: "/", Method: "GET"}},
	}
	jmxPath := openPlanJMX(t, dir, "rate(2/sec) even_arrivals(3 sec) rate(2/sec)",
		[]string{}, []*jmx.LogicControllerSpec{ctrl}, nil)
	jtl := writeJTL(t, dir, "r.jtl", spread(baseMs, 3_000, 6, "ARRIVAL", true))
	_, err := check(t, jmxPath, jtl, 10, 10, strPtr("ARRIVAL"))
	if err == nil || !strings.Contains(err.Error(), "controller động") {
		t.Fatalf("err=%v, muốn chứa 'controller động'", err)
	}
}

func TestOpenModelRejectsLoopGreaterThanOne(t *testing.T) {
	dir := t.TempDir()
	jmxPath := openPlanJMX(t, dir, "rate(2/sec) even_arrivals(3 sec) rate(2/sec)",
		[]string{"ARRIVAL"}, nil, nil)
	jtl := writeJTL(t, dir, "r.jtl", spread(baseMs, 3_000, 6, "ARRIVAL", true))

	mutateJMX(t, jmxPath, func(root *xmlutil.Elem) {
		var loops *xmlutil.Elem
		var walk func(e *xmlutil.Elem)
		walk = func(e *xmlutil.Elem) {
			if loops == nil && e.Local() == "intProp" &&
				e.Get("name") == "LoopController.loops" {
				loops = e
				return
			}
			for _, c := range e.Children {
				walk(c)
			}
		}
		walk(root)
		if loops == nil {
			t.Fatal("không tìm thấy LoopController.loops")
		}
		loops.Text = "2"
	})
	_, err := check(t, jmxPath, jtl, 10, 10, strPtr("ARRIVAL"))
	if err == nil || !strings.Contains(err.Error(), "loops=1") {
		t.Fatalf("err=%v, muốn chứa 'loops=1'", err)
	}
}

func TestOpenModelRejectsLeadingPauseAndTransactionCollision(t *testing.T) {
	dir := t.TempDir()
	jtl := writeJTL(t, dir, "r.jtl", []jtlRow{{tsMs: baseMs, label: "ARRIVAL", success: true}})

	leading := openPlanJMX(t, dir,
		"pause(1 sec) rate(1/sec) even_arrivals(1 sec) rate(1/sec)",
		[]string{"ARRIVAL"}, nil, nil)
	_, err := check(t, leading, jtl, 10, 10, strPtr("ARRIVAL"))
	if err == nil || !strings.Contains(err.Error(), "bắt đầu bằng phase 0 RPS") {
		t.Fatalf("leading-pause err=%v", err)
	}

	collision := openPlanJMX(t, dir, "rate(2/sec) even_arrivals(3 sec) rate(2/sec)",
		[]string{"ARRIVAL"}, nil, strPtr("ARRIVAL"))
	_, err = check(t, collision, jtl, 10, 10, strPtr("ARRIVAL"))
	if err == nil || !strings.Contains(err.Error(), "trùng tên Transaction") {
		t.Fatalf("collision err=%v", err)
	}
}

func TestOpenModelAnalysisCanSucceedWhileConformanceFails(t *testing.T) {
	dir := t.TempDir()
	jmxPath := openPlanJMX(t, dir,
		"rate(10/sec) even_arrivals(2 sec) rate(10/sec)",
		[]string{"ARRIVAL"}, nil, nil)
	rows := []jtlRow{{tsMs: baseMs, label: "ARRIVAL", success: true}}
	res := mustCheck(t, jmxPath, writeJTL(t, dir, "r.jtl", rows), 1, 10, strPtr("ARRIVAL"))

	if res["ok"] != true || res["passed"] != false {
		t.Fatalf("kỳ vọng ok=true passed=false: %v", res)
	}
	if i64(res["requestedCount"]) != 20 || i64(res["achievedCount"]) != 1 {
		t.Fatalf("counts sai: %v", res)
	}
	if i64(res["failedBucketCount"]) != 2 {
		t.Fatalf("failedBucketCount=%v", res["failedBucketCount"])
	}
}

func TestProfileKind(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"a", "b", "c", "d", "e", "f"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name string
		path string
		want string
	}{
		{"closed-no-tst", planJMX(t, filepath.Join(dir, "a"), nil, 0,
			nil, false, []string{"r1"}), "none"},
		{"closed-with-tst", planJMX(t, filepath.Join(dir, "b"),
			[][3]float64{{10, 10, 60}}, 1, nil, false,
			[]string{"r1"}), "tst"},
		{"open-single", openPlanJMX(t, filepath.Join(dir, "c"),
			"rate(10/sec) for 60 sec", []string{"r1"}, nil, nil), "open"},
		{"multi-tst", func() string {
			// Builder rejects two TSTs; clone the element to simulate a multi-timer
			// plan (rejected by evaluator -> NOT_EVALUATED).
			p := planJMX(t, filepath.Join(dir, "e"),
				[][3]float64{{10, 10, 30}}, 1, nil, false,
				[]string{"r1"})
			mutateJMX(t, p, func(root *xmlutil.Elem) {
				tsts := tstElements(root)
				if len(tsts) == 0 {
					t.Fatal("no TST in fixture")
				}
				clone := xmlutil.SortedCopy(tsts[0])
				clone.Parent = tsts[0].Parent
				par := tsts[0].Parent
				idx := tsts[0].Index()
				kids := par.Children
				par.Children = append(kids[:idx+1],
					append([]*xmlutil.Elem{clone}, kids[idx+1:]...)...)
			})
			return p
		}(), "mixed"},
		{"scoped-tst", writePlan(t, filepath.Join(dir, "f.jmx"),
			&jmx.BuildTestPlanOptions{
				PlanName: "S", Host: "example.test", Protocol: "http",
				ScenarioGroups: []*jmx.ScenarioGroupSpec{{
					Group: &jmx.ThreadGroupSpec{
						NumThreads: 2, RampTimeSec: 1},
					Timers: []*jmx.TimerSpec{tstTimer(
						[3]float64{5, 5, 20})},
					Requests: []*jmx.HttpRequest{
						{Name: "r1", Path: "/", Method: "GET"},
					},
				}},
			}), "mixed"},
		{"mixed-groups", writePlan(t, filepath.Join(dir, "mixed.jmx"),
			&jmx.BuildTestPlanOptions{
				PlanName: "M", Host: "example.test", Protocol: "http",
				ScenarioGroups: []*jmx.ScenarioGroupSpec{
					{
						Group: &jmx.OpenModelThreadGroupSpec{
							Schedule: "rate(1/sec) for 10 sec"},
						Requests: []*jmx.HttpRequest{
							{Name: "r1", Path: "/", Method: "GET"},
						},
					},
					{
						Group: &jmx.ConcurrencyThreadGroupSpec{
							Name: "g2", TargetLevel: 2, RampUpSec: 1,
							Steps: 1, HoldSec: 5, Iterations: 1, Unit: "S"},
						Requests: []*jmx.HttpRequest{
							{Name: "r2", Path: "/", Method: "GET"},
						},
					},
				},
			}), "mixed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ProfileKind(tc.path)
			if err != nil {
				t.Fatalf("ProfileKind: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ProfileKind=%q, want %q", got, tc.want)
			}
		})
	}
}
