package tests

// Port of tests/test_real_jmeter_core.py and tests/test_real_jmeter_tst.py —
// plugin-free loopback runs against real JMeter (5.6.3). Skips when JMeter is
// unavailable; never touches non-loopback hosts and never auto-installs plugins.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
	"github.com/neko-labs-hq/mcp-jmeter/internal/throughput"
)

func i64p(v int64) *int64 { return &v }

// runRealJmx executes jmeter -n on a JMX file in workdir, returning samples and combined logs.
func runRealJmx(t *testing.T, dir, name, xml string, timeoutSec int) ([]*jtl.Sample, string) {
	t.Helper()
	jmxPath := filepath.Join(dir, name+".jmx")
	jtlPath := filepath.Join(dir, name+".jtl")
	logPath := filepath.Join(dir, name+".log")
	if err := os.WriteFile(jmxPath, []byte(xml), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := runner.RunTest(&runner.RunOptions{
		TestFile:    jmxPath,
		JtlPath:     &jtlPath,
		LogPath:     &logPath,
		TimeoutSec:  timeoutSec,
		AllowedRoot: &dir,
	})
	if err != nil {
		t.Fatalf("run_test: %v", err)
	}
	blob := res.Stdout + "\n" + res.Stderr
	if data, err := os.ReadFile(logPath); err == nil {
		blob += "\n" + string(data)
	}
	if res.TimedOut {
		t.Fatalf("run bị timeout:\n%s", tail(blob, 4000))
	}
	if res.Returncode != 0 {
		t.Fatalf("rc=%d:\n%s", res.Returncode, tail(blob, 4000))
	}
	if len(res.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", res.Diagnostics)
	}
	samples, err := jtl.LoadSamples(jtlPath, jtl.MaxBytesDefault, true)
	if err != nil {
		t.Fatalf("LoadSamples: %v", err)
	}
	if len(samples) == 0 {
		t.Fatal("JTL rỗng")
	}
	for _, s := range samples {
		if !s.Success {
			t.Fatalf("sample %q fail:\n%s", s.Label, tail(blob, 4000))
		}
	}
	return samples, blob
}

// --- test_real_jmeter_core.py -------------------------------------------------

func TestRealClosedPlanHasExactLeafSampleCount(t *testing.T) {
	exe, err := runner.FindJmeter("")
	if err != nil {
		t.Skipf("JMeter chưa có: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	host, port := hostPort(t, srv)

	xml, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Closed core smoke", Host: host, Protocol: "http", Port: i64p(port),
		ThreadGroups: []*jmx.ThreadGroupSpec{{
			Name: "Closed buyers", NumThreads: 2, RampTimeSec: 1, Loops: 2,
		}},
		Requests: []*jmx.HttpRequest{{
			Name: "closed-health", Path: "/health", Method: "GET",
			ConnectTimeoutMs: i64p(2000), ResponseTimeoutMs: i64p(2000),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	samples, blob := runRealJmx(t, dir, "closed", xml, 45)
	_ = exe
	if strings.Contains(blob, "Starting 0 threads") {
		t.Fatal("JMeter báo Starting 0 threads")
	}
	if len(samples) != 4 {
		t.Fatalf("samples = %d, muốn 4", len(samples))
	}
	for _, s := range samples {
		if s.Label != "closed-health" {
			t.Fatalf("label = %q", s.Label)
		}
	}
}

func TestRealOpenPlanStartsArrivalsAndProducesSuccessfulJtl(t *testing.T) {
	if _, err := runner.FindJmeter(""); err != nil {
		t.Skipf("JMeter chưa có: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	host, port := hostPort(t, srv)

	xml, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Open core smoke", Host: host, Protocol: "http", Port: i64p(port),
		OpenModelGroups: []*jmx.OpenModelThreadGroupSpec{{
			Name:       "Open arrivals",
			Schedule:   "rate(2/sec) even_arrivals(3 sec) rate(2/sec)",
			RandomSeed: 7,
		}},
		Requests: []*jmx.HttpRequest{{
			Name: "open-health", Path: "/health", Method: "GET",
			ConnectTimeoutMs: i64p(2000), ResponseTimeoutMs: i64p(2000),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	samples, blob := runRealJmx(t, dir, "open", xml, 45)
	if !strings.Contains(blob, "Starting OpenModelThreadGroup#") {
		t.Fatal("log thiếu 'Starting OpenModelThreadGroup#'")
	}
	if !strings.Contains(blob, "There will be no more events") {
		t.Fatal("log thiếu 'There will be no more events'")
	}
	for _, s := range samples {
		if s.Label != "open-health" {
			t.Fatalf("label = %q", s.Label)
		}
	}
	if len(samples) < 4 || len(samples) > 8 {
		t.Fatalf("samples = %d, muốn 4..8\n%s", len(samples), tail(blob, 4000))
	}
}

func TestRealMixedPlanRunsIndependentClosedAndOpenGroups(t *testing.T) {
	if _, err := runner.FindJmeter(""); err != nil {
		t.Skipf("JMeter chưa có: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	host, port := hostPort(t, srv)

	xml, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Mixed core smoke", Host: host, Protocol: "http", Port: i64p(port),
		ScenarioGroups: []*jmx.ScenarioGroupSpec{
			{
				Group: &jmx.ThreadGroupSpec{
					Name: "Closed buyers", NumThreads: 2, RampTimeSec: 1, Loops: 2,
				},
				Requests: []*jmx.HttpRequest{{
					Name: "mixed-closed", Path: "/health", Method: "GET",
					ConnectTimeoutMs: i64p(2000), ResponseTimeoutMs: i64p(2000),
				}},
			},
			{
				Group: &jmx.OpenModelThreadGroupSpec{
					Name:       "Open browsers",
					Schedule:   "rate(1/sec) even_arrivals(3 sec) rate(1/sec)",
					RandomSeed: 7,
				},
				Requests: []*jmx.HttpRequest{{
					Name: "mixed-open", Path: "/health", Method: "GET",
					ConnectTimeoutMs: i64p(2000), ResponseTimeoutMs: i64p(2000),
				}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	samples, blob := runRealJmx(t, dir, "mixed", xml, 45)
	var closed, opened int
	for _, s := range samples {
		switch s.Label {
		case "mixed-closed":
			closed++
		case "mixed-open":
			opened++
		default:
			t.Fatalf("label lạ: %q", s.Label)
		}
	}
	if closed != 4 {
		t.Fatalf("closed = %d, muốn 4", closed)
	}
	if opened < 1 || opened > 5 {
		t.Fatalf("opened = %d, muốn 1..5\n%s", opened, tail(blob, 4000))
	}
}

// authHandler returns a token on /login; /me returns 200 only with a matching X-Token header.
type authHandler struct{ token string }

func (h *authHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodPost && r.URL.Path == "/login" {
		fmt.Fprintf(w, `{"token":%q}`, h.token)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/me" &&
		r.Header.Get("X-Token") == h.token {
		fmt.Fprint(w, `{"user":"ok"}`)
		return
	}
	w.WriteHeader(http.StatusUnauthorized)
	fmt.Fprint(w, `{"error":"unauthorized"}`)
}

func TestRealCorrelationFlowLoginExtractsTokenThenAuthenticates(t *testing.T) {
	exe, err := runner.FindJmeter("")
	if err != nil {
		t.Skipf("JMeter chưa có: %v", err)
	}
	_ = exe
	srv := httptest.NewServer(&authHandler{token: "tok-abc-123"})
	defer srv.Close()
	host, port := hostPort(t, srv)

	bodyJSON := "{}"
	xml, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Correlation smoke", Host: host, Protocol: "http", Port: i64p(port),
		ThreadGroups: []*jmx.ThreadGroupSpec{{
			Name: "Correlated flow", NumThreads: 1, Loops: 1,
		}},
		Requests: []*jmx.HttpRequest{
			{
				Name: "login", Path: "/login", Method: "POST",
				Body:             &bodyJSON,
				ConnectTimeoutMs: i64p(2000), ResponseTimeoutMs: i64p(2000),
				Assertions: []*jmx.AssertionSpec{{
					Kind: "response", FieldName: "body", Match: "contains",
					Patterns: []string{"token"},
				}},
				Extractors: []*jmx.ExtractorSpec{{
					Kind: "regex", RefName: "TOKEN",
					Regex:    `"token":"(tok-[^"]+)"`,
					Template: "$1$", MatchNumber: 1, DefaultValue: "NOT_FOUND",
				}},
			},
			{
				Name: "me", Path: "/me", Method: "GET",
				Headers:          map[string]string{"X-Token": "${TOKEN}"},
				ConnectTimeoutMs: i64p(2000), ResponseTimeoutMs: i64p(2000),
				Assertions: []*jmx.AssertionSpec{{
					Kind: "response", FieldName: "body", Match: "contains",
					Patterns: []string{"user"},
				}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	samples, blob := runRealJmx(t, dir, "correlation", xml, 45)
	if len(samples) != 2 || samples[0].Label != "login" || samples[1].Label != "me" {
		t.Fatalf("labels = %v\n%s", samples, tail(blob, 3000))
	}
	for _, s := range samples {
		if !s.Success {
			t.Fatalf("sample %q fail: %s\n%s", s.Label, s.FailureMessage, tail(blob, 3000))
		}
	}
}

func hostPort(t *testing.T, srv *httptest.Server) (string, int64) {
	t.Helper()
	hostport := strings.TrimPrefix(srv.URL, "http://")
	host, portStr, ok := strings.Cut(hostport, ":")
	if !ok {
		t.Fatalf("URL lạ: %s", srv.URL)
	}
	var port int64
	if _, err := fmt.Sscan(portStr, &port); err != nil {
		t.Fatal(err)
	}
	return host, port
}

// --- test_real_jmeter_tst.py ---------------------------------------------------

func TestRealJmeterLoadsAndRunsThroughputShapingTimer(t *testing.T) {
	exe, err := runner.FindJmeter("")
	if err != nil {
		t.Skipf("JMeter chưa có: %v", err)
	}
	if st := plugins.ProbePlugin(exe, plugins.JPGC_TST, nil, ""); st.Status != "available" {
		t.Skipf("jpgc-tst không sẵn sàng (%s): %s. Test không tự cài plugin.",
			st.Status, st.Detail)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	host, port := hostPort(t, srv)

	xml, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Real TST smoke", Host: host, Protocol: "http", Port: i64p(port),
		// duration 3s < profile 5s: JMeter's ~0.5-1s overshoot does not push samples
		// past profile end → afterProfile=0. The trailing empty bucket still passes because
		// allowed=max(1, requested*tol) = 1 at rps=1 per 1s bucket.
		ThreadGroups: []*jmx.ThreadGroupSpec{{
			NumThreads: 1, RampTimeSec: 1, Loops: -1, DurationSec: i64p(3),
		}},
		Requests: []*jmx.HttpRequest{{
			Name: "GET /health", Path: "/health", Method: "GET",
			ConnectTimeoutMs: i64p(2000), ResponseTimeoutMs: i64p(2000),
		}},
		Timers: []*jmx.TimerSpec{{
			Kind: "throughput_shaping",
			ThroughputShapingSteps: []*jmx.ThroughputShapingStep{
				{StartRps: 1, EndRps: 1, DurationSec: 5},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	jmxPath := filepath.Join(dir, "real_tst.jmx")
	jtlPath := filepath.Join(dir, "real_tst.jtl")
	logPath := filepath.Join(dir, "real_tst.log")
	if err := os.WriteFile(jmxPath, []byte(xml), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := runner.RunTest(&runner.RunOptions{
		TestFile: jmxPath, JtlPath: &jtlPath, LogPath: &logPath,
		JmeterBin: exe, TimeoutSec: 30, AllowedRoot: &dir,
	})
	if err != nil {
		t.Fatalf("run_test: %v", err)
	}
	blob := res.Stdout + "\n" + res.Stderr
	if data, err := os.ReadFile(logPath); err == nil {
		blob += "\n" + string(data)
	}
	if res.TimedOut || res.Returncode != 0 {
		t.Fatalf("rc=%d timedOut=%v:\n%s", res.Returncode, res.TimedOut, tail(blob, 4000))
	}
	for _, bad := range []string{"CannotResolveClassException", "ClassNotFoundException", "NoClassDefFoundError"} {
		if strings.Contains(blob, bad) {
			t.Fatalf("log chứa %s:\n%s", bad, tail(blob, 4000))
		}
	}
	samples, err := jtl.LoadSamples(jtlPath, jtl.MaxBytesDefault, true)
	if err != nil {
		t.Fatalf("LoadSamples: %v", err)
	}
	if len(samples) == 0 {
		t.Fatal("JTL rỗng")
	}
	for _, s := range samples {
		if s.Label != "GET /health" {
			t.Fatalf("label = %q", s.Label)
		}
		if !s.Success {
			t.Fatalf("sample fail: %+v\n%s", s, tail(blob, 4000))
		}
	}
	conformance, err := throughput.CheckFiles(jmxPath, jtlPath, 1, 60, nil)
	if err != nil {
		t.Fatalf("CheckFiles: %v", err)
	}
	if conformance["ok"] != true {
		t.Fatalf("conformance = %v", conformance)
	}
	if n, ok := jnum(conformance["requestedCount"]); !ok || n != 5 {
		t.Fatalf("requestedCount = %v", conformance["requestedCount"])
	}
	n, ok := jnum(conformance["achievedCount"])
	if !ok || n < 3 || n > 6 {
		t.Fatalf("achievedCount = %v, muốn 3..6", conformance["achievedCount"])
	}
	if conformance["passed"] != true {
		t.Fatalf("conformance = %v", conformance)
	}
}
