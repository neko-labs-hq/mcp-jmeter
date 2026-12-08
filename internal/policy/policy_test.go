package policy

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestWorkdirDefaultAndOverride(t *testing.T) {
	base := t.TempDir()
	custom := filepath.Join(base, "ws")
	t.Setenv("JMETER_MCP_WORKDIR", custom)

	got, err := Workdir()
	if err != nil {
		t.Fatalf("Workdir: %v", err)
	}
	want, _ := filepath.EvalSymlinks(custom)
	if want == "" {
		want = custom
	}
	if got != want {
		t.Fatalf("Workdir = %q, want %q", got, want)
	}
	info, err := os.Stat(got)
	if err != nil || !info.IsDir() {
		t.Fatalf("workdir not created as dir: %v", err)
	}

	// Default branch uses ./jmeter_workspace under cwd.
	t.Setenv("JMETER_MCP_WORKDIR", "")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tmpCwd := t.TempDir()
	if err := os.Chdir(tmpCwd); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()

	defDir, err := Workdir()
	if err != nil {
		t.Fatalf("default Workdir: %v", err)
	}
	if filepath.Base(defDir) != "jmeter_workspace" {
		t.Fatalf("default Workdir = %q, want suffix jmeter_workspace", defDir)
	}
}

func TestRunAllowed(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"", true},
		{"1", true},
		{"true", true},
		{"yes", true},
		{"0", false},
		{"false", false},
		{"FALSE", false},
		{"no", false},
		{" NO ", false},
	}
	for _, tc := range cases {
		t.Setenv("JMETER_MCP_ALLOW_RUN", tc.val)
		if got := RunAllowed(); got != tc.want {
			t.Errorf("RunAllowed(%q) = %v, want %v", tc.val, got, tc.want)
		}
	}
}

func TestSafePathsAndTraversal(t *testing.T) {
	root := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", root)
	resolvedRoot, err := Workdir()
	if err != nil {
		t.Fatal(err)
	}

	// Relative path inside nested non-existent subdirectories (mustExist=false).
	got, err := Safe(filepath.Join("sub1", "sub2", "plan.jmx"), false)
	if err != nil {
		t.Fatalf("nested Safe: %v", err)
	}
	want := filepath.Join(resolvedRoot, "sub1", "sub2", "plan.jmx")
	if got != want {
		t.Fatalf("nested Safe = %q, want %q", got, want)
	}

	// mustExist=true rejects missing file and accepts existing file.
	if _, err := Safe("missing.jmx", true); err == nil {
		t.Fatal("expected error for missing file with mustExist=true")
	}
	existing := filepath.Join(resolvedRoot, "existing.jmx")
	if err := os.WriteFile(existing, []byte("<jmeterTestPlan/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Safe("existing.jmx", true); err != nil || got != existing {
		t.Fatalf("Safe(existing) = (%q, %v), want (%q, nil)", got, err, existing)
	}

	// Traversal and absolute paths outside workdir are rejected.
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "evil.jmx")
	if err := os.WriteFile(outsideFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		filepath.Join("..", "escape.jmx"),
		filepath.Join("sub", "..", "..", "escape.jmx"),
		outsideFile,
	} {
		if _, err := Safe(bad, false); err == nil {
			t.Errorf("Safe(%q) succeeded, expected rejection", bad)
		}
	}
}

func TestSafeRejectsSymlinkEscapes(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	t.Setenv("JMETER_MCP_WORKDIR", root)
	resolvedRoot, err := Workdir()
	if err != nil {
		t.Fatal(err)
	}

	linkDir := filepath.Join(resolvedRoot, "link_out")
	symlinkOK := true
	if err := os.Symlink(outside, linkDir); err != nil {
		symlinkOK = false
		if runtime.GOOS == "windows" {
			// On non-admin Windows without Developer Mode, NTFS junctions do not
			// require SeCreateSymbolicLinkPrivilege and are resolved by EvalSymlinks.
			out, jerr := exec.Command("cmd", "/c", "mklink", "/J", linkDir, outside).CombinedOutput()
			if jerr != nil {
				t.Skipf("neither symlink nor NTFS junction available: %v / %v (%s)", err, jerr, strings.TrimSpace(string(out)))
			}
			t.Cleanup(func() { _ = os.Remove(linkDir) })
		} else {
			t.Skipf("symlinks not available: %v", err)
		}
	}

	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Direct symlink/junction target outside workdir.
	if got, err := Safe(filepath.Join("link_out", "secret.txt"), false); err == nil {
		t.Fatalf("Safe allowed direct symlink/junction escape: got=%q root=%q outside=%q", got, resolvedRoot, outside)
	}

	// Multi-level non-existent path under a symlinked/junctioned directory.
	if got, err := Safe(filepath.Join("link_out", "a", "b", "new.jmx"), false); err == nil {
		evalLink, eerr := filepath.EvalSymlinks(linkDir)
		t.Fatalf("Safe allowed nested non-existent path under symlink/junction escape: got=%q root=%q outside=%q evalLink=(%q,%v)", got, resolvedRoot, outside, evalLink, eerr)
	}

	t.Run("dangling", func(t *testing.T) {
		if !symlinkOK {
			t.Skip("dangling symlink requires OS symlink privilege")
		}
		dangling := filepath.Join(resolvedRoot, "dangling")
		if err := os.Symlink(filepath.Join(outside, "does-not-exist"), dangling); err != nil {
			t.Fatalf("symlink dangling: %v", err)
		}
		if _, err := Safe(filepath.Join("dangling", "new.jmx"), false); err == nil {
			t.Fatal("Safe allowed dangling symlink")
		}
	})
}

func TestAllowedHostsAndCheckHost(t *testing.T) {
	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", "")
	if AllowedHosts() != nil {
		t.Fatalf("expected nil AllowedHosts when unset")
	}
	if err := CheckHost("anything.example.com"); err != nil {
		t.Fatalf("CheckHost unset failed: %v", err)
	}

	t.Setenv("JMETER_MCP_ALLOWED_HOSTS", " Api.Example.com , .staging.local , ")
	got := AllowedHosts()
	if len(got) != 2 || got[0] != "api.example.com" || got[1] != ".staging.local" {
		t.Fatalf("AllowedHosts = %#v", got)
	}

	for _, okHost := range []string{"api.example.com", "API.EXAMPLE.COM", "app.staging.local", "a.b.staging.local"} {
		if err := CheckHost(okHost); err != nil {
			t.Errorf("CheckHost(%q) failed: %v", okHost, err)
		}
	}
	for _, badHost := range []string{"evil.com", "staging.local", "myapi.example.com"} {
		err := CheckHost(badHost)
		if err == nil {
			t.Errorf("CheckHost(%q) succeeded, expected error", badHost)
		} else if !strings.Contains(err.Error(), "JMETER_MCP_ALLOWED_HOSTS") {
			t.Errorf("CheckHost(%q) error = %v", badHost, err)
		}
	}
}

func TestNumericEnvCaps(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
	}{
		{"", 0},
		{"0", 0},
		{"-10", 0},
		{"abc", 0},
		{"10abc", 0},
		{" 42 ", 42},
	}
	for _, tc := range cases {
		t.Setenv("JMETER_MCP_MAX_THREADS", tc.raw)
		t.Setenv("JMETER_MCP_MAX_DURATION_SEC", tc.raw)
		t.Setenv("JMETER_MCP_MAX_CONCURRENT_RUNS", tc.raw)
		if got := MaxThreads(); got != tc.want {
			t.Errorf("MaxThreads(%q) = %d, want %d", tc.raw, got, tc.want)
		}
		if got := MaxDurationSec(); got != tc.want {
			t.Errorf("MaxDurationSec(%q) = %d, want %d", tc.raw, got, tc.want)
		}
		if got := MaxConcurrentRuns(); got != int(tc.want) {
			t.Errorf("MaxConcurrentRuns(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}
}
