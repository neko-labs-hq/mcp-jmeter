package runner

// Tests for runner heap arguments, concurrency slots (pure logic; real-process
// tree-kill tests live in treekill_test.go), and plugin preflight/diagnostics.

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// --- helpers ---

func i64p(v int64) *int64 { return &v }

func writeText(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
}

// fakeJmeterHome creates <tmp>/apache-jmeter-5.6.3/{bin,lib/ext} with a stub
// launcher whose script prints the requested output (args, version, or class errors).
func fakeJmeterHome(t *testing.T, scriptBody string) (home, launcher string) {
	t.Helper()
	home = filepath.Join(t.TempDir(), "apache-jmeter-5.6.3")
	bin := filepath.Join(home, "bin")
	for _, d := range []string{bin, filepath.Join(home, "lib", "ext")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS == "windows" {
		launcher = filepath.Join(bin, "jmeter.bat")
		writeText(t, launcher, "@echo off\r\n"+scriptBody+"\r\n", 0o600)
	} else {
		launcher = filepath.Join(bin, "jmeter")
		writeText(t, launcher, "#!/bin/sh\n"+scriptBody+"\n", 0o700)
	}
	return home, launcher
}

func makeJar(t *testing.T, path string, entries ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for _, e := range entries {
		w, err := zw.Create(e)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte("class bytes"))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

const tstClassEntry = "kg/apc/jmeter/timers/VariableThroughputTimer.class"

const tstJMX = `<?xml version="1.0"?>
<jmeterTestPlan>
  <hashTree>
    <TestPlan testclass="TestPlan" enabled="true"/>
    <hashTree>
      <kg.apc.jmeter.timers.VariableThroughputTimer
        testclass="kg.apc.jmeter.timers.VariableThroughputTimer"
        enabled="false">
        <collectionProp name="load_profile"/>
      </kg.apc.jmeter.timers.VariableThroughputTimer>
      <hashTree/>
    </hashTree>
  </hashTree>
</jmeterTestPlan>
`

// --- heap_mb (test_runner_heap.py) ---

func TestHeapArgsNoneMeansNoIntervention(t *testing.T) {
	s, err := heapArgs(nil)
	if err != nil || s != "" {
		t.Fatalf("heapArgs(nil)=%q,%v", s, err)
	}
}

func TestHeapArgsFormat(t *testing.T) {
	for _, tc := range []struct {
		mb   int64
		want string
	}{
		{128, "-Xms128m -Xmx128m -XX:MaxMetaspaceSize=256m"},
		{512, "-Xms512m -Xmx512m -XX:MaxMetaspaceSize=256m"},
		{1024, "-Xms1024m -Xmx1024m -XX:MaxMetaspaceSize=256m"},
		{4096, "-Xms4096m -Xmx4096m -XX:MaxMetaspaceSize=1024m"},
		{65536, "-Xms65536m -Xmx65536m -XX:MaxMetaspaceSize=1024m"},
	} {
		got, err := heapArgs(i64p(tc.mb))
		if err != nil || got != tc.want {
			t.Fatalf("heapArgs(%d)=%q,%v muốn %q", tc.mb, got, err, tc.want)
		}
	}
}

func TestHeapArgsXmsEqualsXmx(t *testing.T) {
	s, err := heapArgs(i64p(2048))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, "-Xms2048m") || !strings.Contains(s, "-Xmx2048m") {
		t.Fatalf("heap=%q", s)
	}
}

func TestHeapArgsMetaspaceCaps(t *testing.T) {
	s, _ := heapArgs(i64p(65536))
	if !strings.Contains(s, "MaxMetaspaceSize=1024m") {
		t.Fatalf("heap=%q", s)
	}
	s, _ = heapArgs(i64p(128))
	if !strings.Contains(s, "MaxMetaspaceSize=256m") {
		t.Fatalf("heap=%q", s)
	}
}

func TestHeapArgsRejectsOutOfRange(t *testing.T) {
	for _, bad := range []int64{0, 127, 65537, -1024} {
		_, err := heapArgs(i64p(bad))
		if err == nil || !strings.Contains(err.Error(), "128..65536") {
			t.Fatalf("heapArgs(%d) err=%v", bad, err)
		}
	}
}

func envValue(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return kv[len(prefix):], true
		}
	}
	return "", false
}

func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	old, had := os.LookupEnv(key)
	os.Unsetenv(key)
	t.Cleanup(func() {
		if had {
			os.Setenv(key, old)
		}
	})
}

func TestChildEnvNoHeapWhenNil(t *testing.T) {
	unsetEnvForTest(t, "HEAP")
	_, launcher := fakeJmeterHome(t, "exit 0")
	env, err := childEnv(launcher, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envValue(env, "HEAP"); ok {
		t.Fatal("HEAP không được đặt khi heap_mb=None")
	}
}

func TestChildEnvSetsHeap(t *testing.T) {
	_, launcher := fakeJmeterHome(t, "exit 0")
	env, err := childEnv(launcher, i64p(512))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := envValue(env, "HEAP"); got != "-Xms512m -Xmx512m -XX:MaxMetaspaceSize=256m" {
		t.Fatalf("HEAP=%q", got)
	}
}

func TestChildEnvHeapOverridesExisting(t *testing.T) {
	t.Setenv("HEAP", "-Xms1g -Xmx1g")
	_, launcher := fakeJmeterHome(t, "exit 0")
	env, err := childEnv(launcher, i64p(2048))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := envValue(env, "HEAP"); got != "-Xms2048m -Xmx2048m -XX:MaxMetaspaceSize=512m" {
		t.Fatalf("HEAP=%q", got)
	}
}

func TestChildEnvPreservesJmeterBinHomeNormalization(t *testing.T) {
	t.Setenv("JMETER_BIN", "/stale/jmeter/bin")
	_, launcher := fakeJmeterHome(t, "exit 0")
	env, err := childEnv(launcher, i64p(1024))
	if err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Dir(launcher)
	wantBin := binDir + string(os.PathSeparator)
	if runtime.GOOS == "windows" {
		if got, ok := envValue(env, "JMETER_BIN"); !ok || got != wantBin {
			t.Fatalf("JMETER_BIN=%q (ok=%v) muốn %q", got, ok, wantBin)
		}
	} else {
		if got, ok := envValue(env, "JMETER_BIN"); ok {
			t.Fatalf("JMETER_BIN=%q phải được unset trên POSIX", got)
		}
	}
	if got, _ := envValue(env, "JMETER_HOME"); got != filepath.Dir(binDir) {
		t.Fatalf("JMETER_HOME=%q", got)
	}
}

func TestRunTestHeapErrorBeforeFindingLauncher(t *testing.T) {
	dir := t.TempDir()
	jmx := filepath.Join(dir, "t.jmx")
	writeText(t, jmx, "<jmeterTestPlan/>", 0o600)
	// Omit JmeterBin (host may lack JMeter); heap validation error must take precedence.
	_, err := RunTest(&RunOptions{TestFile: jmx, HeapMb: i64p(64)})
	if err == nil || !strings.Contains(err.Error(), "heap_mb") {
		t.Fatalf("err=%v, muốn chứa 'heap_mb'", err)
	}
}

func TestOpenModelRunForcesCLIExitWithoutOverridingCaller(t *testing.T) {
	var script string
	if runtime.GOOS == "windows" {
		script = "@echo %*"
	} else {
		script = "echo \"$@\""
	}
	_, launcher := fakeJmeterHome(t, script)
	jmx := filepath.Join(t.TempDir(), "open.jmx")
	writeText(t, jmx,
		`<jmeterTestPlan><hashTree><OpenModelThreadGroup `+
			`testclass="OpenModelThreadGroup"/></hashTree></jmeterTestPlan>`, 0o600)

	res, err := RunTest(&RunOptions{TestFile: jmx, JmeterBin: launcher, TimeoutSec: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Returncode != 0 {
		t.Fatalf("rc=%d stderr=%s", res.Returncode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "-Jjmeterengine.force.system.exit=true") {
		t.Fatalf("stdout=%q thiếu force.system.exit=true", res.Stdout)
	}

	res, err = RunTest(&RunOptions{
		TestFile: jmx, JmeterBin: launcher, TimeoutSec: 10,
		Properties: map[string]string{"jmeterengine.force.system.exit": "false"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Stdout, "-Jjmeterengine.force.system.exit=false") ||
		strings.Contains(res.Stdout, "-Jjmeterengine.force.system.exit=true") {
		t.Fatalf("stdout=%q", res.Stdout)
	}
}

func TestGenerateReportHeapErrorBeforeFindingLauncher(t *testing.T) {
	dir := t.TempDir()
	jtl := filepath.Join(dir, "a.jtl")
	writeText(t, jtl, "x", 0o600)
	_, err := GenerateReport(jtl, filepath.Join(dir, "rep"), "", 10, i64p(99999))
	if err == nil || !strings.Contains(err.Error(), "heap_mb") {
		t.Fatalf("err=%v, muốn chứa 'heap_mb'", err)
	}
}

// --- run slots (test_runner_slots.py) ---

// chiemSlot occupies a slot in runSlots; tests run sequentially so no lock is needed.
func chiemSlot(t *testing.T) {
	t.Helper()
	select {
	case runSlots <- struct{}{}:
	default:
		t.Fatal("runSlots đã đầy")
	}
}

func slotCount() int { return len(runSlots) }

func TestRunTestWaitsThenGivesUpWhenSlotsFull(t *testing.T) {
	oldSlots, oldTimeout := runSlots, runQueueTimeoutSec
	runSlots = make(chan struct{}, 1)
	runQueueTimeoutSec = 1 // seconds — min of envInt
	t.Cleanup(func() { runSlots, runQueueTimeoutSec = oldSlots, oldTimeout })

	chiemSlot(t) // occupy the only slot to simulate a running JVM

	jmx := filepath.Join(t.TempDir(), "plan.jmx")
	writeText(t, jmx, "<jmeterTestPlan/>", 0o600)
	_, launcher := fakeJmeterHome(t, "exit 0")

	start := time.Now()
	_, err := RunTest(&RunOptions{TestFile: jmx, JmeterBin: launcher, TimeoutSec: 5})
	if err == nil || !strings.Contains(err.Error(), "JMETER_MCP_MAX_CONCURRENT_RUNS") {
		t.Fatalf("err=%v, muốn chứa JMETER_MCP_MAX_CONCURRENT_RUNS", err)
	}
	if time.Since(start) < time.Second {
		t.Fatalf("run_test không chờ hàng đợi: %v", time.Since(start))
	}
	// The simulated running JVM slot must neither be stolen nor prematurely released.
	if slotCount() != 1 {
		t.Fatalf("slotCount=%d, muốn 1", slotCount())
	}
	<-runSlots
}

func TestRunTestReleasesSlotOnSuccess(t *testing.T) {
	oldSlots := runSlots
	runSlots = make(chan struct{}, 1)
	t.Cleanup(func() { runSlots = oldSlots })

	jmx := filepath.Join(t.TempDir(), "plan.jmx")
	writeText(t, jmx, "<jmeterTestPlan/>", 0o600)
	_, launcher := fakeJmeterHome(t, "exit 0")

	res, err := RunTest(&RunOptions{TestFile: jmx, JmeterBin: launcher, TimeoutSec: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Returncode != 0 {
		t.Fatalf("rc=%d stderr=%s", res.Returncode, res.Stderr)
	}
	if slotCount() != 0 {
		t.Fatalf("slotCount=%d sau run thành công, muốn 0", slotCount())
	}
}

func TestRunTestReleasesSlotOnJVMTimeout(t *testing.T) {
	oldSlots := runSlots
	runSlots = make(chan struct{}, 1)
	t.Cleanup(func() { runSlots = oldSlots })

	jmx := filepath.Join(t.TempDir(), "plan.jmx")
	writeText(t, jmx, "<jmeterTestPlan/>", 0o600)
	sleep := "ping -n 60 127.0.0.1 > nul"
	if runtime.GOOS != "windows" {
		sleep = "sleep 60"
	}
	_, launcher := fakeJmeterHome(t, sleep)

	res, err := RunTest(&RunOptions{TestFile: jmx, JmeterBin: launcher, TimeoutSec: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || res.Returncode != -1 {
		t.Fatalf("TimedOut=%v rc=%d", res.TimedOut, res.Returncode)
	}
	if !strings.Contains(res.Stderr, "Bị giết sau") {
		t.Fatalf("stderr=%q", res.Stderr)
	}
	if slotCount() != 0 {
		t.Fatalf("slotCount=%d sau timeout, muốn 0", slotCount())
	}
}

func TestGenerateReportWaitsThenGivesUpWhenSlotsFull(t *testing.T) {
	oldSlots, oldTimeout := runSlots, runQueueTimeoutSec
	runSlots = make(chan struct{}, 1)
	runQueueTimeoutSec = 1
	t.Cleanup(func() { runSlots, runQueueTimeoutSec = oldSlots, oldTimeout })

	chiemSlot(t)

	dir := t.TempDir()
	jtl := filepath.Join(dir, "run.jtl")
	writeText(t, jtl, "timeStamp,elapsed\n", 0o600)
	_, launcher := fakeJmeterHome(t, "exit 0")

	_, err := GenerateReport(jtl, filepath.Join(dir, "report"), launcher, 5, nil)
	if err == nil || !strings.Contains(err.Error(), "JMETER_MCP_MAX_CONCURRENT_RUNS") {
		t.Fatalf("err=%v", err)
	}
	if slotCount() != 1 {
		t.Fatalf("slotCount=%d, muốn 1", slotCount())
	}
	<-runSlots
}

func TestGenerateReportReleasesSlotWhenDone(t *testing.T) {
	oldSlots := runSlots
	runSlots = make(chan struct{}, 1)
	t.Cleanup(func() { runSlots = oldSlots })

	dir := t.TempDir()
	jtl := filepath.Join(dir, "run.jtl")
	writeText(t, jtl, "timeStamp,elapsed\n", 0o600)
	_, launcher := fakeJmeterHome(t, "exit 0")

	res, err := GenerateReport(jtl, filepath.Join(dir, "report"), launcher, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Returncode != 0 {
		t.Fatalf("rc=%d stderr=%s", res.Returncode, res.Stderr)
	}
	if slotCount() != 0 {
		t.Fatalf("slotCount=%d, muốn 0", slotCount())
	}
}

// --- plugin preflight + diagnostics ---

func TestMissingPluginStopsBeforeSubprocess(t *testing.T) {
	home, launcher := fakeJmeterHome(t, "exit 0")
	makeJar(t, filepath.Join(home, "lib", "ext", "tst.jar"), "") // empty jar -> missing
	// Missing class entry triggers probe missing status.
	jmx := filepath.Join(t.TempDir(), "test.jmx")
	writeText(t, jmx, tstJMX, 0o600)

	_, err := RunTest(&RunOptions{TestFile: jmx, JmeterBin: launcher, TimeoutSec: 5})
	if err == nil {
		t.Fatal("RunTest phải lỗi khi plugin thiếu")
	}
	msg := err.Error()
	for _, want := range []string{"jpgc-tst",
		"kg.apc.jmeter.timers.VariableThroughputTimer",
		"PluginsManagerCMD install jpgc-tst", "không tự cài"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message thiếu %q: %s", want, msg)
		}
	}
}

func TestLongRemoteAliasIsRejectedBeforeSubprocess(t *testing.T) {
	home, launcher := fakeJmeterHome(t, "exit 0")
	makeJar(t, filepath.Join(home, "lib", "ext", "tst.jar"), tstClassEntry)
	jmx := filepath.Join(t.TempDir(), "test.jmx")
	writeText(t, jmx, tstJMX, 0o600)

	_, err := RunTest(&RunOptions{
		TestFile: jmx, JmeterBin: launcher, TimeoutSec: 5,
		ExtraArgs: []string{"--runremote"},
	})
	if err == nil || !strings.Contains(err.Error(), "remote") {
		t.Fatalf("err=%v, muốn chứa 'remote'", err)
	}
}

func TestRuntimeClassFailureIsReturnedAsStructuredDiagnostic(t *testing.T) {
	var script string
	if runtime.GOOS == "windows" {
		script = "@echo CannotResolveClassException: kg.apc.jmeter.timers.VariableThroughputTimer& exit /b 1"
	} else {
		script = "echo 'CannotResolveClassException: kg.apc.jmeter.timers.VariableThroughputTimer'\nexit 1"
	}
	home, launcher := fakeJmeterHome(t, script)
	makeJar(t, filepath.Join(home, "lib", "ext", "tst.jar"), tstClassEntry)
	jmx := filepath.Join(t.TempDir(), "test.jmx")
	writeText(t, jmx, tstJMX, 0o600)

	res, err := RunTest(&RunOptions{TestFile: jmx, JmeterBin: launcher, TimeoutSec: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Returncode != 1 {
		t.Fatalf("rc=%d", res.Returncode)
	}
	if len(res.Diagnostics) == 0 {
		t.Fatalf("diagnostics rỗng; stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}
	if res.Diagnostics[0]["pluginId"] != "jpgc-tst" {
		t.Fatalf("diagnostics[0]=%v", res.Diagnostics[0])
	}
	d := res.AsDict()
	diags, _ := d["diagnostics"].([]map[string]any)
	if len(diags) == 0 || diags[0]["installCommand"] != "PluginsManagerCMD install jpgc-tst" {
		t.Fatalf("as_dict diagnostics=%v", d["diagnostics"])
	}
}

var _ = fmt.Sprint // keep fmt import for quick debugging
