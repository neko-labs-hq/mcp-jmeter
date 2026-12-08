package plugins

// Port of tests/test_plugin_preflight.py — plugin preflight: look up actual classes,
// do not guess JAR names, and never auto-install.

import (
	"archive/zip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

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

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fakeHome(t *testing.T) (home, launcher string) {
	t.Helper()
	home = filepath.Join(t.TempDir(), "apache-jmeter-5.6.3")
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(filepath.Join(home, "lib", "ext"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "jmeter"
	if runtime.GOOS == "windows" {
		name = "jmeter.bat"
	}
	launcher = filepath.Join(bin, name)
	writeFile(t, launcher, "@echo off\n")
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

func reqIDs(reqs []Requirement) []string {
	var out []string
	for _, r := range reqs {
		out = append(out, r.PluginID)
	}
	return out
}

func TestRequirementsIncludeDisabledElement(t *testing.T) {
	jmx := filepath.Join(t.TempDir(), "disabled.jmx")
	writeFile(t, jmx, tstJMX)
	reqs, err := RequirementsFromJmx(jmx)
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 1 || reqs[0].PluginID != JPGC_TST.PluginID {
		t.Fatalf("reqs=%v", reqIDs(reqs))
	}
}

func TestRequirementDetectedFromAuthoritativeClassOnGenericTag(t *testing.T) {
	jmx := filepath.Join(t.TempDir(), "generic.jmx")
	writeFile(t, jmx,
		`<jmeterTestPlan><Timer `+
			`class="kg.apc.jmeter.timers.VariableThroughputTimer" `+
			`testclass="kg.apc.jmeter.timers.VariableThroughputTimer" `+
			`enabled="true"/></jmeterTestPlan>`)
	reqs, err := RequirementsFromJmx(jmx)
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 1 || reqs[0].PluginID != JPGC_TST.PluginID {
		t.Fatalf("reqs=%v", reqIDs(reqs))
	}
}

func TestGenericTagWithOnlyTestclassIsNotTreatedAsPlugin(t *testing.T) {
	jmx := filepath.Join(t.TempDir(), "false-positive.jmx")
	writeFile(t, jmx,
		`<jmeterTestPlan><Timer `+
			`testclass="kg.apc.jmeter.timers.VariableThroughputTimer" `+
			`enabled="true"/></jmeterTestPlan>`)
	reqs, err := RequirementsFromJmx(jmx)
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 0 {
		t.Fatalf("reqs=%v, muốn rỗng", reqIDs(reqs))
	}
}

func TestProbeFindsExactClassInArbitrarilyNamedJar(t *testing.T) {
	home, launcher := fakeHome(t)
	archive := filepath.Join(home, "lib", "ext", "anything-versioned-9.9.jar")
	makeJar(t, archive, JPGC_TST.ClassEntry())

	status := ProbePlugin(launcher, JPGC_TST, nil, "")
	if status.Status != "available" {
		t.Fatalf("status=%s detail=%s", status.Status, status.Detail)
	}
	if status.ClassLocation == nil ||
		!strings.Contains(*status.ClassLocation, archive) ||
		!strings.Contains(*status.ClassLocation, JPGC_TST.ClassEntry()) {
		t.Fatalf("classLocation=%v", status.ClassLocation)
	}
}

func TestProbeIgnoresZipAndLooseClassesLikeJmeter(t *testing.T) {
	home, launcher := fakeHome(t)
	ext := filepath.Join(home, "lib", "ext")
	loose := filepath.Join(ext, filepath.FromSlash(JPGC_TST.ClassEntry()))
	writeFile(t, loose, "class bytes")
	makeJar(t, filepath.Join(ext, "plugin.zip"), JPGC_TST.ClassEntry())

	if st := ProbePlugin(launcher, JPGC_TST, nil, ""); st.Status != "missing" {
		t.Fatalf("status=%s, muốn missing", st.Status)
	}
}

func TestProbeReportsDuplicateClassDefinitionsAsUnknown(t *testing.T) {
	home, launcher := fakeHome(t)
	makeJar(t, filepath.Join(home, "lib", "old.jar"), JPGC_TST.ClassEntry())
	makeJar(t, filepath.Join(home, "lib", "ext", "new.jar"), JPGC_TST.ClassEntry())

	status := ProbePlugin(launcher, JPGC_TST, nil, "")
	if status.Status != "unknown" {
		t.Fatalf("status=%s", status.Status)
	}
	if !strings.Contains(status.Detail, "nhiều lần") {
		t.Fatalf("detail=%q", status.Detail)
	}
}

func TestProbeReportsMissingForCompleteStandardTree(t *testing.T) {
	_, launcher := fakeHome(t)
	status := ProbePlugin(launcher, JPGC_TST, nil, "")
	if status.Status != "missing" {
		t.Fatalf("status=%s", status.Status)
	}
	if !strings.Contains(status.Detail, JPGC_TST.ClassEntry()) {
		t.Fatalf("detail=%q", status.Detail)
	}
}

func TestProbeReportsUnknownForCorruptArchive(t *testing.T) {
	home, launcher := fakeHome(t)
	writeFile(t, filepath.Join(home, "lib", "ext", "broken.jar"), "not a zip")
	status := ProbePlugin(launcher, JPGC_TST, nil, "")
	if status.Status != "unknown" {
		t.Fatalf("status=%s", status.Status)
	}
	if !strings.Contains(status.Detail, "broken.jar") {
		t.Fatalf("detail=%q", status.Detail)
	}
}

func TestProbeReportsUnknownForCustomLauncher(t *testing.T) {
	launcher := filepath.Join(t.TempDir(), "run-jmeter.cmd")
	writeFile(t, launcher, "@echo off\n")
	status := ProbePlugin(launcher, JPGC_TST, nil, "")
	if status.Status != "unknown" {
		t.Fatalf("status=%s", status.Status)
	}
	if status.JmeterHome != nil {
		t.Fatalf("jmeterHome=%v, muốn nil", *status.JmeterHome)
	}
}

func TestExternalClasspathPreventsFalseMissing(t *testing.T) {
	home, launcher := fakeHome(t)
	writeFile(t, filepath.Join(home, "bin", "user.properties"),
		"user.classpath=C:/custom/jmeter-classes\n")
	if st := ProbePlugin(launcher, JPGC_TST, nil, ""); st.Status != "unknown" {
		t.Fatalf("status=%s, muốn unknown", st.Status)
	}
}

func TestPerInvocationClasspathIsScannedBeforeMissingDecision(t *testing.T) {
	_, launcher := fakeHome(t)
	external := filepath.Join(t.TempDir(), "external-tst.jar")
	makeJar(t, external, JPGC_TST.ClassEntry())

	status := ProbePlugin(launcher, JPGC_TST,
		map[string]string{"user.classpath": external}, t.TempDir())
	if status.Status != "available" {
		t.Fatalf("status=%s detail=%s", status.Status, status.Detail)
	}
	if status.ClassLocation == nil || !strings.Contains(*status.ClassLocation, external) {
		t.Fatalf("classLocation=%v", status.ClassLocation)
	}
}

func TestAmbientClasspathDoesNotChangeOfficialLauncherProbe(t *testing.T) {
	_, launcher := fakeHome(t)
	t.Setenv("CLASSPATH", filepath.Join(t.TempDir(), "unrelated.jar"))
	if st := ProbePlugin(launcher, JPGC_TST, nil, ""); st.Status != "missing" {
		t.Fatalf("status=%s, muốn missing", st.Status)
	}
}

func TestClassLoadingDiagnosticIsActionable(t *testing.T) {
	output := "CannotResolveClassException: " + JPGC_TST.ClassName
	rows := DiagnoseClassLoading(output, []Requirement{JPGC_TST})
	if len(rows) != 1 {
		t.Fatalf("rows=%v", rows)
	}
	if rows[0]["pluginId"] != "jpgc-tst" ||
		rows[0]["installCommand"] != "PluginsManagerCMD install jpgc-tst" {
		t.Fatalf("row=%v", rows[0])
	}
	if !strings.Contains(rows[0]["message"].(string), "không tự cài") {
		t.Fatalf("message=%v", rows[0]["message"])
	}
}

func TestNoDiagnosticWithoutJavaLoadSignature(t *testing.T) {
	if rows := DiagnoseClassLoading("ordinary failure", []Requirement{JPGC_TST}); rows != nil {
		t.Fatalf("rows=%v, muốn nil", rows)
	}
}
