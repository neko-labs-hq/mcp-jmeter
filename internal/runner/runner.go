// Package runner locates and executes JMeter in non-GUI mode.
//
// * Never launches the GUI.
// * Rejects path traversal and accepts only existing .jmx files.
// * Equivalent to shell=False: passes argv directly to exec.Cmd.
// * Enforces timeouts by killing the entire process tree (launcher + child JVM).
package runner

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

// propNameRe matches valid -J property names: letters, digits, '.', '_', '-'.
var propNameRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]+$`)

// errOrphanGuardUnsupported indicates the platform lacks orphan containment
// (currently non-Linux POSIX). Callers distinguish unsupported (warn) from
// real containment failures (reject execution).
var errOrphanGuardUnsupported = errors.New("orphan containment không hỗ trợ trên nền tảng này")

// errorlevelRe matches "errorlevel=N" printed by jmeter.bat before pause on error.
var errorlevelRe = regexp.MustCompile(`(?m)^errorlevel=(\d+)\s*$`)

// DefaultTimeoutSec is the default 1800s timeout for run_test.
const DefaultTimeoutSec = 1800

// MaxConcurrentRuns caps concurrent JMeter JVMs within a single process, always
// enabled (default 2, min 1). It is authoritative: every RunTest / GenerateReport
// in the process goes through runSlots, including MCP tools (internal/server)
// and worker JMeterExecutor (internal/distributed). Unlike the opt-in server-side
// fail-fast semaphore, this layer queues up to runQueueTimeoutSec before failing.
var MaxConcurrentRuns = envInt("JMETER_MCP_MAX_CONCURRENT_RUNS", 2, 1)

var runQueueTimeoutSec = envInt("JMETER_MCP_RUN_QUEUE_TIMEOUT_SEC", 120, 1)

// runSlots is a channel semaphore holding MaxConcurrentRuns JVM slots.
var runSlots = make(chan struct{}, MaxConcurrentRuns)

func envInt(name string, def, min int) int {
	v, err := strconv.Atoi(os.Getenv(name))
	if err != nil || v < min {
		v = def
	}
	if v < min {
		v = min
	}
	return v
}

// NotFoundError indicates that no JMeter executable was found.
type NotFoundError struct{ Msg string }

func (e *NotFoundError) Error() string { return e.Msg }

// RunError represents a JMeter execution or validation error.
type RunError struct{ Msg string }

func (e *RunError) Error() string { return e.Msg }

func rerr(format string, args ...any) *RunError {
	return &RunError{Msg: fmt.Sprintf(format, args...)}
}

// RunResult holds the outcome of a jmeter -n invocation.
type RunResult struct {
	Returncode  int
	Stdout      string
	Stderr      string
	JtlPath     *string
	ReportDir   *string
	LogPath     *string
	Command     []string
	DurationSec float64
	TimedOut    bool
	Diagnostics []map[string]any
}

// AsDict converts RunResult into a JSON-ready response map.
func (r *RunResult) AsDict() map[string]any {
	stdout := r.Stdout
	if len(stdout) > 20000 {
		stdout = stdout[len(stdout)-20000:]
	}
	stderr := r.Stderr
	if len(stderr) > 8000 {
		stderr = stderr[len(stderr)-8000:]
	}
	diags := r.Diagnostics
	if diags == nil {
		diags = []map[string]any{}
	}
	return map[string]any{
		"returncode":  r.Returncode,
		"timedOut":    r.TimedOut,
		"jtlPath":     ptrVal(r.JtlPath),
		"reportDir":   ptrVal(r.ReportDir),
		"logPath":     ptrVal(r.LogPath),
		"command":     r.Command,
		"durationSec": math.RoundToEven(r.DurationSec*100) / 100,
		"stdout":      stdout,
		"stderr":      stderr,
		"diagnostics": diags,
	}
}

// ptrVal dereferences *string, returning nil (JSON null) if nil or the string value.
func ptrVal(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func heapArgs(heapMB *int64) (string, error) {
	if heapMB == nil {
		return "", nil
	}
	v := *heapMB
	if v < 128 || v > 65536 {
		return "", rerr("heap_mb=%d ngoài khoảng cho phép 128..65536 MB. "+
			"Đặt lớn hơn RAM thật thì JVM không khởi động được.", v)
	}
	meta := v / 4
	if meta < 256 {
		meta = 256
	}
	if meta > 1024 {
		meta = 1024
	}
	return fmt.Sprintf("-Xms%dm -Xmx%dm -XX:MaxMetaspaceSize=%dm", v, v, meta), nil
}

// childEnv builds the child process environment with normalized JMETER_BIN/JMETER_HOME/HEAP.
func childEnv(exe string, heapMB *int64) ([]string, error) {
	env := os.Environ()
	binDir := filepath.Dir(exe)
	ext := strings.ToLower(filepath.Ext(exe))
	if ext == ".bat" || ext == ".cmd" {
		env = setEnv(env, "JMETER_BIN", binDir+string(os.PathSeparator))
	} else {
		env = unsetEnv(env, "JMETER_BIN")
	}
	if strings.EqualFold(filepath.Base(binDir), "bin") {
		env = setEnv(env, "JMETER_HOME", filepath.Dir(binDir))
	}
	heap, err := heapArgs(heapMB)
	if err != nil {
		return nil, err
	}
	if heap != "" {
		env = setEnv(env, "HEAP", heap)
	}
	return env, nil
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	for i, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func unsetEnv(env []string, key string) []string {
	prefix := key + "="
	out := env[:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, prefix) {
			out = append(out, kv)
		}
	}
	return out
}

// realReturncode extracts the true exit code when running via jmeter.bat.
func realReturncode(rc int, stdout string) int {
	if rc != 0 {
		return rc
	}
	m := errorlevelRe.FindStringSubmatch(stdout)
	if len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil && v != 0 {
			return v
		}
	}
	return rc
}

// runJmeterCommand executes a JMeter command with a timeout that kills the process tree.
// Returns (stdout, stderr, returncodeRaw, timedOut, error).
func runJmeterCommand(argv []string, env []string, timeoutSec int, cwd string) (string, string, int, bool, error) {
	return runJmeterCommandContext(context.Background(), argv, env, timeoutSec, cwd)
}

// runJmeterCommandExec runs via exec.Cmd (used on non-Linux POSIX; Windows
// dispatches to runJmeterCommandWinContext via its build-tagged file).
func runJmeterCommandExec(ctx context.Context, argv []string, env []string, timeoutSec int, cwd string) (string, string, int, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout = &lockedBuffer{}
	cmd.Stderr = &lockedBuffer{}
	cmd.Stdin = nil // DEVNULL: jmeter.bat invokes pause on error
	if env != nil {
		cmd.Env = env
	}
	if cwd != "" {
		cmd.Dir = cwd
	}
	spawnProc(cmd)

	stdoutBuf, _ := cmd.Stdout.(*lockedBuffer)
	stderrBuf, _ := cmd.Stderr.(*lockedBuffer)

	if err := cmd.Start(); err != nil {
		return "", "", -1, false, err
	}
	// Attach the process tree to an OS-level containment mechanism so children die
	// if the parent is forcibly killed, preventing orphaned load-generating JVMs.
	// On Windows, containment errors reject execution; on non-Linux POSIX, an
	// unsupported sentinel logs a warning.
	releaseGuard, guardErr := guardChild(cmd)
	if guardErr != nil {
		if errors.Is(guardErr, errOrphanGuardUnsupported) {
			log.Printf("runner: %v — JVM có thể sống sót nếu process cha bị kill cưỡng bức", guardErr)
			releaseGuard = func() {}
		} else {
			killTree(cmd)
			_ = cmd.Process.Kill()
			wdone := make(chan struct{})
			go func() { _ = cmd.Wait(); close(wdone) }()
			select {
			case <-wdone:
			case <-time.After(10 * time.Second):
			}
			return "", "", -1, false, fmt.Errorf("process containment thất bại: %w", guardErr)
		}
	}
	defer releaseGuard()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timeout := time.Duration(timeoutSec) * time.Second
	select {
	case err := <-done:
		rc := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				rc = ee.ExitCode()
			} else {
				return stdoutBuf.String(), stderrBuf.String(), -1, false, err
			}
		}
		return stdoutBuf.String(), stderrBuf.String(), rc, false, nil
	case <-time.After(timeout):
		killTree(cmd)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
		return stdoutBuf.String(), stderrBuf.String(), -1, true, nil
	case <-ctx.Done():
		killTree(cmd)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
		return stdoutBuf.String(), stderrBuf.String(), -1, true, ctx.Err()
	}
}

// lockedBuffer is a mutex-synchronized buffer so cmd.Wait does not race with output reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// FindJmeter searches for the JMeter launcher in order: explicit arg -> env -> PATH.
func FindJmeter(explicit string) (string, error) {
	var candidates []string
	if explicit != "" {
		candidates = append(candidates, explicit)
	}
	for _, envVar := range []string{"JMETER_BIN", "JMETER_HOME"} {
		if v := os.Getenv(envVar); v != "" {
			candidates = append(candidates, v)
		}
	}

	var launcherNames []string
	if runtime.GOOS == "windows" {
		launcherNames = []string{"jmeter.bat", "jmeter.cmd", "jmeter"}
	} else {
		launcherNames = []string{"jmeter", "jmeter.sh"}
	}

	for _, cand := range candidates {
		p := cand
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			abs, _ := filepath.Abs(p)
			return abs, nil
		}
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			for _, base := range []string{filepath.Join(p, "bin"), p} {
				for _, name := range launcherNames {
					exe := filepath.Join(base, name)
					if st, err := os.Stat(exe); err == nil && st.Mode().IsRegular() {
						abs, _ := filepath.Abs(exe)
						return abs, nil
					}
				}
			}
		}
	}

	if which, err := exec.LookPath("jmeter"); err == nil {
		abs, _ := filepath.Abs(which)
		return abs, nil
	}

	return "", &NotFoundError{Msg: "Không tìm thấy JMeter. Đặt một trong hai biến môi trường:\n" +
		"  JMETER_HOME=<thư mục giải nén apache-jmeter-x.y.z>\n" +
		"  JMETER_BIN=<đường dẫn đầy đủ tới bin/jmeter.bat hoặc bin/jmeter>\n" +
		"hoặc thêm bin/ của JMeter vào PATH."}
}

var versionRe = regexp.MustCompile(`\b(\d+\.\d+(?:\.\d+)?)\b`)

// JmeterVersion runs jmeter -v and extracts the version number from the banner.
func JmeterVersion(jmeterBin string, timeoutSec int) (string, error) {
	exe, err := FindJmeter(jmeterBin)
	if err != nil {
		return "", err
	}
	env, err := childEnv(exe, nil)
	if err != nil {
		return "", err
	}
	out, errS, rawRc, timedOut, err := runJmeterCommand([]string{exe, "-v"}, env, timeoutSec, "")
	if err != nil {
		return "", err
	}
	if timedOut {
		return "", rerr("jmeter -v quá %ds không xong", timeoutSec)
	}
	blob := out + "\n" + errS
	if realReturncode(rawRc, out) != 0 {
		short := strings.TrimSpace(blob)
		if len(short) > 800 {
			short = short[:800]
		}
		return "", rerr("%s chạy thất bại khi gọi -v.\n%s", exe, short)
	}
	m := versionRe.FindStringSubmatch(blob)
	if m == nil {
		short := strings.TrimSpace(blob)
		if len(short) > 400 {
			short = short[:400]
		}
		return "", rerr("Không đọc được phiên bản từ output của %s. Output đầu: %s", exe, short)
	}
	return m[1], nil
}

func validateProps(properties map[string]string) (map[string]string, error) {
	clean := map[string]string{}
	for k, v := range properties {
		if !propNameRe.MatchString(k) {
			return nil, rerr("Tên property không hợp lệ: %q. Chỉ cho phép chữ, số, '.', '_', '-'.", k)
		}
		clean[k] = v
	}
	return clean, nil
}

func resolveJmx(testFile string, allowedRoot *string) (string, error) {
	p, err := filepath.Abs(testFile)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "", rerr("Không tìm thấy file test: %s", testFile)
	}
	if strings.ToLower(filepath.Ext(p)) != ".jmx" {
		return "", rerr("Chỉ nhận file .jmx, nhận được: %s", filepath.Base(p))
	}
	if err := ensureWithinRoot(p, allowedRoot); err != nil {
		return "", err
	}
	return p, nil
}

// ensureWithinRoot is the defense-in-depth check for every path handed to
// JMeter, not just the JMX input. It rejects lexical escapes and symlinked
// components so JtlPath/LogPath/ReportDir cannot be used to write outside the
// caller's sandbox.
func ensureWithinRoot(p string, root *string) error {
	if root == nil {
		return nil
	}
	rel, err := filepath.Rel(*root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return rerr("Đường dẫn %s nằm ngoài thư mục được phép (%s).", p, *root)
	}
	cur := *root
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return rerr("Đường dẫn %s đi qua symlink %s; từ chối để giữ sandbox.", p, cur)
		}
	}
	return nil
}

func resolveOutputPath(p string, root *string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if err := ensureWithinRoot(abs, root); err != nil {
		return "", err
	}
	return abs, nil
}

// usesOpenModelGroup reports whether the JMX contains a thread group that spawns
// its own threads (OpenModelThreadGroup or ConcurrencyThreadGroup), whose
// housekeeping workers keep the JVM alive unless jmeterengine.force.system.exit is set.
func usesOpenModelGroup(jmx string) bool {
	data, err := os.ReadFile(jmx)
	if err != nil {
		return false
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		return false
	}
	for _, el := range root.Iter() {
		if el.Local() == "OpenModelThreadGroup" {
			return true
		}
		if el.Get("testclass") == "OpenModelThreadGroup" {
			return true
		}
		if strings.HasSuffix(el.Local(), ".ConcurrencyThreadGroup") ||
			strings.HasSuffix(el.Get("testclass"), ".ConcurrencyThreadGroup") ||
			strings.HasSuffix(el.Get("testclass"), "ConcurrencyThreadGroup") {
			return true
		}
	}
	return false
}

// RunOptions configures a RunTest invocation.
type RunOptions struct {
	Context          context.Context
	TestFile         string
	JtlPath          *string
	ReportDir        *string
	LogPath          *string
	Properties       map[string]string
	JmeterBin        string
	TimeoutSec       int
	AllowedRoot      *string
	ExtraArgs        []string
	HeapMb           *int64
	OnProgress       func(ProgressUpdate)
	ProgressInterval time.Duration
}

// RunTest executes `jmeter -n -t <jmx>` and returns the result.
func RunTest(o *RunOptions) (*RunResult, error) {
	if _, err := heapArgs(o.HeapMb); err != nil {
		return nil, err
	}
	exe, err := FindJmeter(o.JmeterBin)
	if err != nil {
		return nil, err
	}
	var root *string
	if o.AllowedRoot != nil {
		abs, err := filepath.Abs(*o.AllowedRoot)
		if err != nil {
			return nil, err
		}
		root = &abs
	}
	jmx, err := resolveJmx(o.TestFile, root)
	if err != nil {
		return nil, err
	}
	cleanProperties, err := validateProps(o.Properties)
	if err != nil {
		return nil, err
	}
	if usesOpenModelGroup(jmx) {
		// JMeter 5.6.x keeps Open Model housekeeping workers alive for a 60s idle
		// timeout, making the test look hung. Safe default for CLI runs.
		if _, ok := cleanProperties["jmeterengine.force.system.exit"]; !ok {
			cleanProperties["jmeterengine.force.system.exit"] = "true"
		}
	}

	reqs, err := plugins.RequirementsFromJmx(jmx)
	if err != nil {
		return nil, err
	}
	for _, req := range reqs {
		status := plugins.ProbePlugin(exe, req, cleanProperties, filepath.Dir(jmx))
		if status.Status == "missing" {
			return nil, rerr("%s", plugins.MissingPluginMessage(status))
		}
	}

	timeout := o.TimeoutSec
	if timeout <= 0 {
		timeout = DefaultTimeoutSec
	}
	cmd := []string{exe, "-n", "-t", jmx}

	var jtlResolved *string
	if o.JtlPath != nil {
		jtl, err := resolveOutputPath(*o.JtlPath, root)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(jtl), 0o755); err != nil {
			return nil, err
		}
		if err := ensureWithinRoot(jtl, root); err != nil {
			return nil, err
		}
		if _, err := os.Stat(jtl); err == nil {
			return nil, rerr("File JTL đã tồn tại: %s. JMeter sẽ ghi nối tiếp và trộn "+
				"số liệu của hai lần chạy. Đổi tên hoặc xoá trước.", jtl)
		}
		jtlResolved = &jtl
		cmd = append(cmd, "-l", jtl)
	}

	var logResolved *string
	if o.LogPath != nil {
		lg, err := resolveOutputPath(*o.LogPath, root)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(lg), 0o755); err != nil {
			return nil, err
		}
		if err := ensureWithinRoot(lg, root); err != nil {
			return nil, err
		}
		logResolved = &lg
		cmd = append(cmd, "-j", lg)
	}

	var rdResolved *string
	if o.ReportDir != nil {
		if o.JtlPath == nil {
			return nil, rerr("Muốn tạo report (-o) thì phải có jtl_path (-l).")
		}
		rd, err := resolveOutputPath(*o.ReportDir, root)
		if err != nil {
			return nil, err
		}
		if entries, err := os.ReadDir(rd); err == nil && len(entries) > 0 {
			return nil, rerr("Thư mục report %s đã tồn tại và không rỗng — JMeter sẽ báo lỗi. Chọn thư mục khác.", rd)
		}
		rdResolved = &rd
		cmd = append(cmd, "-e", "-o", rd)
	}

	// Emit -J flags in deterministic order since Go map iteration is randomized.
	propKeys := make([]string, 0, len(cleanProperties))
	for k := range cleanProperties {
		propKeys = append(propKeys, k)
	}
	// Sort property keys for deterministic command construction.
	sortedKeys := append([]string(nil), propKeys...)
	for i := 0; i < len(sortedKeys); i++ {
		for j := i + 1; j < len(sortedKeys); j++ {
			if sortedKeys[j] < sortedKeys[i] {
				sortedKeys[i], sortedKeys[j] = sortedKeys[j], sortedKeys[i]
			}
		}
	}
	for _, k := range sortedKeys {
		cmd = append(cmd, "-J"+k+"="+cleanProperties[k])
	}

	blockedArgs := map[string]bool{"-g": true, "-r": true, "-R": true, "--runremote": true, "--remotestart": true}
	for _, arg := range o.ExtraArgs {
		if arg == "" || strings.HasPrefix(arg, "-t") || blockedArgs[arg] ||
			strings.HasPrefix(arg, "--runremote=") || strings.HasPrefix(arg, "--remotestart=") {
			return nil, rerr("extra_args không cho phép %q (đổi test file hoặc chạy remote).", arg)
		}
		cmd = append(cmd, arg)
	}

	env, err := childEnv(exe, o.HeapMb)
	if err != nil {
		return nil, err
	}

	started := time.Now()
	// Wait for an available server JVM slot; plugin preflight above does not need a slot.
	select {
	case runSlots <- struct{}{}:
	case <-time.After(time.Duration(runQueueTimeoutSec) * time.Second):
		return nil, rerr("Đã có %d JVM JMeter chạy song song (trần của server, "+
			"JMETER_MCP_MAX_CONCURRENT_RUNS) và hàng đợi quá %ds không có chỗ trống. "+
			"JVM JMeter rất nặng; hãy đợi các test đang chạy xong hoặc hạ tải.",
			MaxConcurrentRuns, runQueueTimeoutSec)
	}
	var out, errS string
	var rawRc int
	var timedOut bool
	func() {
		defer func() { <-runSlots }()
		var progCancel context.CancelFunc
		var progWg sync.WaitGroup
		if o.OnProgress != nil && jtlResolved != nil {
			interval := o.ProgressInterval
			if interval <= 0 {
				interval = 2 * time.Second
			}
			baseCtx := o.Context
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			var progCtx context.Context
			progCtx, progCancel = context.WithCancel(baseCtx)
			counter := newJTLTailCounter()
			jtlTarget := *jtlResolved
			runStarted := time.Now()
			progWg.Add(1)
			go func() {
				defer progWg.Done()
				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				for {
					select {
					case <-progCtx.Done():
						return
					case <-ticker.C:
						samples, errs, _ := counter.Poll(jtlTarget)
						elapsed := time.Since(runStarted).Seconds()
						errPct := 0.0
						if samples > 0 {
							errPct = float64(errs) * 100.0 / float64(samples)
						}
						rps := 0.0
						if elapsed > 0 {
							rps = float64(samples) / elapsed
						}
						o.OnProgress(ProgressUpdate{
							ElapsedSec: elapsed,
							Samples:    samples,
							Errors:     errs,
							ErrorPct:   errPct,
							CurrentRPS: rps,
						})
					}
				}
			}()
		}
		out, errS, rawRc, timedOut, err = runJmeterCommandContext(o.Context, cmd, env, timeout, filepath.Dir(jmx))
		if progCancel != nil {
			progCancel()
			progWg.Wait()
		}
	}()
	if err != nil {
		return nil, err
	}
	elapsed := time.Since(started).Seconds()

	var rc int
	if timedOut {
		rc = -1
		errS = fmt.Sprintf("Bị giết sau %ds. Kiểm tra Lop Count = -1 mà không bật "+
			"Scheduler, hoặc duration quá dài.\n%s", timeout, errS)
	} else {
		rc = realReturncode(rawRc, out)
	}
	diagnostics := plugins.DiagnoseClassLoading(out+"\n"+errS, reqs)

	return &RunResult{
		Returncode:  rc,
		Stdout:      out,
		Stderr:      errS,
		JtlPath:     jtlResolved,
		ReportDir:   rdResolved,
		LogPath:     logResolved,
		Command:     cmd,
		DurationSec: elapsed,
		TimedOut:    timedOut,
		Diagnostics: diagnostics,
	}, nil
}

// GenerateReport builds an HTML dashboard from an existing JTL (jmeter -g <jtl> -o <dir>).
func GenerateReport(jtlPath, reportDir, jmeterBin string, timeoutSec int, heapMB *int64) (*RunResult, error) {
	return GenerateReportContext(context.Background(), jtlPath, reportDir, jmeterBin, timeoutSec, heapMB)
}

// GenerateReportContext is GenerateReport with client-disconnect cancellation.
func GenerateReportContext(ctx context.Context, jtlPath, reportDir, jmeterBin string, timeoutSec int, heapMB *int64) (*RunResult, error) {
	if _, err := heapArgs(heapMB); err != nil {
		return nil, err
	}
	exe, err := FindJmeter(jmeterBin)
	if err != nil {
		return nil, err
	}
	jtl, err := filepath.Abs(jtlPath)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(jtl); err != nil || !st.Mode().IsRegular() {
		return nil, rerr("Không tìm thấy JTL: %s", jtl)
	}
	rd, err := filepath.Abs(reportDir)
	if err != nil {
		return nil, err
	}
	if entries, err := os.ReadDir(rd); err == nil && len(entries) > 0 {
		return nil, rerr("Thư mục report %s đã tồn tại và không rỗng.", rd)
	}
	if timeoutSec <= 0 {
		timeoutSec = 600
	}
	cmd := []string{exe, "-g", jtl, "-o", rd}
	env, err := childEnv(exe, heapMB)
	if err != nil {
		return nil, err
	}
	started := time.Now()
	select {
	case runSlots <- struct{}{}:
	case <-time.After(time.Duration(runQueueTimeoutSec) * time.Second):
		return nil, rerr("Đã có %d JVM JMeter chạy song song (trần của server, "+
			"JMETER_MCP_MAX_CONCURRENT_RUNS) và hàng đợi quá %ds không có chỗ trống.",
			MaxConcurrentRuns, runQueueTimeoutSec)
	}
	var out, errS string
	var rawRc int
	var timedOut bool
	func() {
		defer func() { <-runSlots }()
		out, errS, rawRc, timedOut, err = runJmeterCommandContext(ctx, cmd, env, timeoutSec, "")
	}()
	if err != nil {
		return nil, err
	}
	var rc int
	if timedOut {
		rc = -1
		errS = fmt.Sprintf("Quá %ds\n%s", timeoutSec, errS)
	} else {
		rc = realReturncode(rawRc, out)
	}
	return &RunResult{
		Returncode:  rc,
		Stdout:      out,
		Stderr:      errS,
		JtlPath:     &jtl,
		ReportDir:   &rd,
		Command:     cmd,
		DurationSec: time.Since(started).Seconds(),
		TimedOut:    timedOut,
	}, nil
}
