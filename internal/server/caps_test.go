package server

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCheckLoadCaps tests branches of JMETER_MCP_MAX_THREADS / MAX_DURATION_SEC.
func TestCheckLoadCaps(t *testing.T) {
	dur := int64(60)

	// Unset env -> all plans pass (opt-in, preserves default).
	t.Setenv("JMETER_MCP_MAX_THREADS", "")
	t.Setenv("JMETER_MCP_MAX_DURATION_SEC", "")
	if err := checkLoadCaps(100000, true, nil, true); err != nil {
		t.Fatalf("cap tắt phải cho qua: %v", err)
	}

	// Empty/invalid/<=0 values are treated as unset.
	for _, v := range []string{"abc", "0", "-5"} {
		t.Setenv("JMETER_MCP_MAX_THREADS", v)
		if err := checkLoadCaps(100000, false, nil, false); err != nil {
			t.Fatalf("MAX_THREADS=%q phải coi như unset: %v", v, err)
		}
	}

	// Peak exceeds cap -> reject; within cap -> pass.
	t.Setenv("JMETER_MCP_MAX_THREADS", "100")
	t.Setenv("JMETER_MCP_MAX_DURATION_SEC", "")
	if err := checkLoadCaps(101, false, nil, false); err == nil {
		t.Fatal("peak 101 > cap 100 phải bị chặn")
	}
	if err := checkLoadCaps(100, false, nil, false); err != nil {
		t.Fatalf("peak 100 = cap phải qua: %v", err)
	}
	// Open model (dynamic peak) when cap is set -> fail-closed.
	if err := checkLoadCaps(0, true, nil, false); err == nil {
		t.Fatal("peak unbounded + MAX_THREADS phải fail-closed")
	}

	// Duration exceeds cap -> reject; unbounded -> fail-closed.
	t.Setenv("JMETER_MCP_MAX_THREADS", "")
	t.Setenv("JMETER_MCP_MAX_DURATION_SEC", "120")
	if err := checkLoadCaps(10, false, &dur, false); err != nil {
		t.Fatalf("60s < cap 120 phải qua: %v", err)
	}
	long := int64(121)
	if err := checkLoadCaps(10, false, &long, false); err == nil {
		t.Fatal("121s > cap 120 phải bị chặn")
	}
	if err := checkLoadCaps(10, false, nil, true); err == nil {
		t.Fatal("duration unbounded + MAX_DURATION_SEC phải fail-closed")
	}
}

// TestCreateTestPlanThreadCap verifies cap enforcement via the public path before writing JMX.
func TestCreateTestPlanThreadCap(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", dir)
	t.Setenv("JMETER_MCP_MAX_THREADS", "50")

	args := map[string]any{
		"file_name":   "cap.jmx",
		"host":        "example.com",
		"num_threads": int64(51),
		"requests": []any{
			map[string]any{"name": "r", "path": "/", "method": "GET"},
		},
	}
	out := CreateTestPlan(args)
	if ok, _ := out["ok"].(bool); ok {
		t.Fatal("51 threads > cap 50 phải bị chặn")
	}
	// JMX file must not be created when blocked.
	if _, err := os.Stat(filepath.Join(dir, "cap.jmx")); !os.IsNotExist(err) {
		t.Fatal("cap bị chặn mà JMX vẫn được ghi")
	}

	// Within cap -> created normally.
	args["num_threads"] = int64(50)
	args["file_name"] = "cap_ok.jmx"
	out = CreateTestPlan(args)
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("50 threads = cap phải tạo được: %v", out)
	}
}

// TestCreateTestPlanDurationCap rejects loops=-1 without duration when cap is set.
func TestCreateTestPlanDurationCap(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", dir)
	t.Setenv("JMETER_MCP_MAX_DURATION_SEC", "300")

	// loops=-1 without duration_sec -> unbounded -> reject.
	out := CreateTestPlan(map[string]any{
		"file_name": "forever.jmx",
		"host":      "example.com",
		"loops":     int64(-1),
		"requests": []any{
			map[string]any{"name": "r", "path": "/", "method": "GET"},
		},
	})
	if ok, _ := out["ok"].(bool); ok {
		t.Fatal("plan vô hạn + duration cap phải bị chặn")
	}
	// Adding duration_sec within cap -> pass.
	out = CreateTestPlan(map[string]any{
		"file_name":    "bounded.jmx",
		"host":         "example.com",
		"loops":        int64(-1),
		"duration_sec": int64(60),
		"requests": []any{
			map[string]any{"name": "r", "path": "/", "method": "GET"},
		},
	})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("plan bounded trong cap phải qua: %v", out)
	}
}

// TestAcquireRunAdmission tests admission semaphore for JMETER_MCP_MAX_CONCURRENT_RUNS.
func TestAcquireRunAdmission(t *testing.T) {
	t.Setenv("JMETER_MCP_MAX_CONCURRENT_RUNS", "1")

	release, err := acquireRunAdmission()
	if err != nil {
		t.Fatalf("slot đầu phải lấy được: %v", err)
	}
	// Second slot while busy -> reject immediately (no waiting).
	if _, err := acquireRunAdmission(); err == nil {
		t.Fatal("slot thứ 2 phải bị từ chối")
	}
	release()
	// Re-acquiring succeeds after release.
	release2, err := acquireRunAdmission()
	if err != nil {
		t.Fatalf("sau release phải lấy được: %v", err)
	}
	release2()

	// Cap disabled -> unlimited.
	t.Setenv("JMETER_MCP_MAX_CONCURRENT_RUNS", "")
	for i := 0; i < 5; i++ {
		r, err := acquireRunAdmission()
		if err != nil {
			t.Fatalf("cap tắt lần %d phải qua: %v", i, err)
		}
		defer r()
	}
}
