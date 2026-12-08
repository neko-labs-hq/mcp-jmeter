package server

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
)

// workloadJMX creates a closed plan + Throughput Shaping Timer rate(10/sec) for
// 20s -> measurable profile, requested ~200 sample starts.
func workloadJMX(t *testing.T, dir string, withTST bool) string {
	t.Helper()
	opts := &jmx.BuildTestPlanOptions{
		PlanName: "W", Host: "example.test", Protocol: "http",
		ThreadGroups: []*jmx.ThreadGroupSpec{{NumThreads: 10, RampTimeSec: 1}},
		Requests: []*jmx.HttpRequest{
			{Name: "GET /", Path: "/", Method: "GET"},
		},
	}
	if withTST {
		opts.Timers = []*jmx.TimerSpec{{
			Kind: "throughput_shaping",
			ThroughputShapingSteps: []*jmx.ThroughputShapingStep{
				{StartRps: 10, EndRps: 10, DurationSec: 20},
			},
		}}
	}
	xml, err := jmx.BuildTestPlan(opts)
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	path := filepath.Join(dir, "plan.jmx")
	if err := os.WriteFile(path, []byte(xml), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// workloadJTL writes a CSV JTL with `count` sample starts spaced 100ms apart.
func workloadJTL(t *testing.T, dir string, count int) string {
	t.Helper()
	path := filepath.Join(dir, "s.jtl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := csv.NewWriter(f)
	w.Write([]string{"timeStamp", "elapsed", "label", "responseCode",
		"success", "Latency", "Connect", "allThreads", "grpThreads",
		"bytes", "sentBytes", "failureMessage", "threadName"})
	base := int64(1_700_000_000_000)
	for i := 0; i < count; i++ {
		w.Write([]string{strconv.FormatInt(base+int64(i)*100, 10), "10",
			"GET /", "200", "true", "8", "2", "10", "10", "100", "20",
			"", "TG 1-1"})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckWorkloadAttainment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", dir)

	t.Run("met", func(t *testing.T) {
		jmxPath := workloadJMX(t, dir, true)
		jtlPath := workloadJTL(t, dir, 200)
		out := checkWorkloadAttainment(jmxPath, jtlPath)
		if out["status"] != "MET" {
			t.Fatalf("status=%v out=%v", out["status"], out)
		}
	})

	t.Run("not-met", func(t *testing.T) {
		jmxPath := workloadJMX(t, dir, true)
		jtlPath := workloadJTL(t, dir, 40)
		out := checkWorkloadAttainment(jmxPath, jtlPath)
		if out["status"] != "NOT_MET" {
			t.Fatalf("status=%v out=%v", out["status"], out)
		}
	})

	t.Run("not-evaluated-plain-closed", func(t *testing.T) {
		jmxPath := workloadJMX(t, dir, false)
		jtlPath := workloadJTL(t, dir, 50)
		out := checkWorkloadAttainment(jmxPath, jtlPath)
		if out["status"] != "NOT_EVALUATED" {
			t.Fatalf("status=%v out=%v", out["status"], out)
		}
	})

	t.Run("error-missing-jtl", func(t *testing.T) {
		jmxPath := workloadJMX(t, dir, true)
		out := checkWorkloadAttainment(jmxPath,
			filepath.Join(dir, "missing.jtl"))
		if out["status"] != "ERROR" {
			t.Fatalf("status=%v out=%v", out["status"], out)
		}
	})
}

// openWorkloadJMX builds an Open Model plan at rate(5/sec) for 10s with a
// 2-request journey: marker "journey-start" (counted) + "fetch-data".
func openWorkloadJMX(t *testing.T, dir string) string {
	t.Helper()
	xml, err := jmx.BuildTestPlan(&jmx.BuildTestPlanOptions{
		PlanName: "Open", Host: "example.test", Protocol: "http",
		OpenModelGroups: []*jmx.OpenModelThreadGroupSpec{
			{Schedule: "rate(5/sec) even_arrivals(10 sec)", OnSampleError: "continue"},
		},
		Requests: []*jmx.HttpRequest{
			{Name: "journey-start", Path: "/start", Method: "GET"},
			{Name: "fetch-data", Path: "/data", Method: "GET"},
		},
	})
	if err != nil {
		t.Fatalf("BuildTestPlan: %v", err)
	}
	path := filepath.Join(dir, "open.jmx")
	if err := os.WriteFile(path, []byte(xml), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// openWorkloadJTL writes `markers` journey-start samples interleaved with 2x
// fetch-data samples; evaluator must count only marker (journey starts).
func openWorkloadJTL(t *testing.T, dir string, markers int) string {
	t.Helper()
	path := filepath.Join(dir, "open.jtl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := csv.NewWriter(f)
	w.Write([]string{"timeStamp", "elapsed", "label", "responseCode",
		"success", "Latency", "Connect", "allThreads", "grpThreads",
		"bytes", "sentBytes", "failureMessage", "threadName"})
	base := int64(1_700_000_000_000)
	for i := 0; i < markers*2; i++ {
		ts := base + int64(i)*100
		label := "fetch-data"
		if i%2 == 0 {
			label = "journey-start"
		}
		w.Write([]string{strconv.FormatInt(ts, 10), "10", label, "200",
			"true", "8", "2", "10", "10", "100", "20", "", "TG 1-1"})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckWorkloadAttainmentOpenModel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", dir)

	t.Run("met-counts-journey-starts-only", func(t *testing.T) {
		jmxPath := openWorkloadJMX(t, dir)
		// 50 marker samples (~50 journey starts in 10s @5/sec) + 100
		// fetch-data samples — 150 total HTTP samples, only 50 starts.
		jtlPath := openWorkloadJTL(t, dir, 50)
		out := checkWorkloadAttainment(jmxPath, jtlPath)
		if out["status"] != "MET" {
			t.Fatalf("status=%v out=%v", out["status"], out)
		}
		if got := out["achievedCount"]; fmt.Sprint(got) != "50" {
			t.Fatalf("achievedCount=%v, want 50 (chỉ journey starts, "+
				"không đếm fetch-data)", got)
		}
	})

	t.Run("not-met", func(t *testing.T) {
		jmxPath := openWorkloadJMX(t, dir)
		jtlPath := openWorkloadJTL(t, dir, 10)
		out := checkWorkloadAttainment(jmxPath, jtlPath)
		if out["status"] != "NOT_MET" {
			t.Fatalf("status=%v out=%v", out["status"], out)
		}
	})
}
