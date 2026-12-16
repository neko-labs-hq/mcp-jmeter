package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
)

// runTestFn is a test seam (equivalent to monkeypatching runner.run_test in
// Python). Production always uses runner.RunTest.
var runTestFn = runner.RunTest

// ValidateTestPlan runs a transformed smoke-test plan: 1 thread, 1 loop.
func ValidateTestPlan(args map[string]any) map[string]any {
	return ValidateTestPlanContext(context.Background(), args)
}

// ValidateTestPlanContext passes the MCP request context to the JMeter
// subprocess so a client disconnect kills the local JVM instead of waiting
// for timeout_sec.
func ValidateTestPlanContext(ctx context.Context, args map[string]any) map[string]any {
	release, err := acquireRunAdmission()
	if err != nil {
		return errDict(err)
	}
	defer release()
	out, err := validateTestPlanImpl(ctx, args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func validateTestPlanImpl(ctx context.Context, a map[string]any) (map[string]any, error) {
	jmxPath, err := policy.Safe(pyStr(mustKeyOr(a, "jmx_file")), true)
	if err != nil {
		return nil, err
	}
	data, err := authorizeRun(jmxPath)
	if err != nil {
		return nil, err
	}
	validationXML, err := jmx.BuildValidationPlan(string(data),
		pyBool(mget(a, "allow_state_changing_requests", false)))
	if err != nil {
		return nil, err
	}
	timeout, err := strictInt(mget(a, "timeout_sec", int64(300)), "timeout_sec")
	if err != nil {
		return nil, err
	}
	props, err := parseStringProperties(a)
	if err != nil {
		return nil, err
	}

	workdir, err := policy.Workdir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(jmxPath)
	base := stem(jmxPath) + "_validation_"
	tmp, err := os.CreateTemp(dir, base+"*.jmx")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(validationXML); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return nil, err
	}
	tmp.Close()
	defer os.Remove(tmpPath)

	jtlPath := strings.TrimSuffix(tmpPath, filepath.Ext(tmpPath)) + ".jtl"
	logPath := strings.TrimSuffix(tmpPath, filepath.Ext(tmpPath)) + ".log"
	var onProgress func(runner.ProgressUpdate)
	if hasProgress(ctx) {
		emitProgress(ctx, 0, nil, "Running validation smoke test...")
		onProgress = func(u runner.ProgressUpdate) {
			emitProgress(ctx, float64(u.Samples), nil, fmt.Sprintf(
				"JMeter validation running (%.0fs elapsed, %d samples, %.1f%% errors, %.1f req/s)",
				u.ElapsedSec, u.Samples, u.ErrorPct, u.CurrentRPS))
		}
	}
	res, err := runTestFn(&runner.RunOptions{
		Context:     ctx,
		TestFile:    tmpPath,
		JtlPath:     &jtlPath,
		LogPath:     &logPath,
		Properties:  props,
		TimeoutSec:  int(timeout),
		AllowedRoot: &workdir,
		OnProgress:  onProgress,
	})
	if err != nil {
		return nil, err
	}
	out := res.AsDict()
	out["ok"] = res.Returncode == 0 && !res.TimedOut
	out["sampleCount"] = 0
	if _, err := os.Stat(jtlPath); err == nil {
		samples, serr := jtl.LoadSamples(jtlPath, jtl.MaxBytesDefault, true)
		if serr != nil {
			var pe *jtl.ParseError
			if asParseError(serr, &pe) {
				out["ok"] = false
				out["jtlNote"] = fmt.Sprintf("Validation không sinh sample hợp lệ: %s", serr.Error())
			} else {
				return nil, serr
			}
		} else {
			var failures []map[string]any
			for _, s := range samples {
				if !s.Success {
					failures = append(failures, map[string]any{
						"label": s.Label, "code": s.ResponseCode, "message": s.FailureMessage,
					})
				}
			}
			out["sampleCount"] = len(samples)
			if len(failures) > 20 {
				failures = failures[:20]
			}
			out["failures"] = failures
			if len(samples) == 0 {
				out["ok"] = false
				out["jtlNote"] = "Validation không sinh sample nào; plan có thể bị skip hoặc không có sampler."
			} else if len(failures) > 0 {
				out["ok"] = false
			}
		}
	} else {
		out["ok"] = false
		out["jtlNote"] = "Validation không sinh sample nào; plan có thể bị skip hoặc không có sampler."
	}
	return out, nil
}

func asParseError(err error, target **jtl.ParseError) bool {
	if pe, ok := err.(*jtl.ParseError); ok {
		*target = pe
		return true
	}
	return false
}

// RunTest executes a test plan in non-GUI mode and writes a JTL file.
func RunTest(args map[string]any) map[string]any {
	return RunTestContext(context.Background(), args)
}

// RunTestContext passes the MCP request context to runner.RunTest.
func RunTestContext(ctx context.Context, args map[string]any) map[string]any {
	release, err := acquireRunAdmission()
	if err != nil {
		return errDict(err)
	}
	defer release()
	out, err := runTestImpl(ctx, args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func runTestImpl(ctx context.Context, a map[string]any) (map[string]any, error) {
	jmxPath, err := policy.Safe(pyStr(mustKeyOr(a, "jmx_file")), true)
	if err != nil {
		return nil, err
	}
	if _, err := authorizeRun(jmxPath); err != nil {
		return nil, err
	}

	var jtlPath string
	if jtlName := a["jtl_name"]; jtlName != nil && pyStr(jtlName) != "" {
		jtlPath, err = policy.Safe(pyStr(jtlName), false)
		if err != nil {
			return nil, err
		}
	} else {
		// UUID instead of second-granularity timestamp: avoids collisions within the same second.
		jtlPath = uniqueJtlPath(jmxPath)
	}

	var reportDir *string
	if pyBool(mget(a, "generate_html_report", false)) {
		rd := strings.TrimSuffix(jtlPath, filepath.Ext(jtlPath)) + "_report"
		reportDir = &rd
	}
	logPath := strings.TrimSuffix(jtlPath, filepath.Ext(jtlPath)) + ".log"

	props, err := parseStringProperties(a)
	if err != nil {
		return nil, err
	}
	timeout, err := strictInt(mget(a, "timeout_sec", int64(1800)), "timeout_sec")
	if err != nil {
		return nil, err
	}
	var heap *int64
	if hv, ok := a["heap_mb"]; ok && hv != nil {
		h, err := strictInt(hv, "heap_mb")
		if err != nil {
			return nil, err
		}
		heap = &h
	}
	workdir, err := policy.Workdir()
	if err != nil {
		return nil, err
	}
	var onProgress func(runner.ProgressUpdate)
	if hasProgress(ctx) {
		emitProgress(ctx, 0, nil, fmt.Sprintf("Launching JMeter for %s...", filepath.Base(jmxPath)))
		onProgress = func(u runner.ProgressUpdate) {
			emitProgress(ctx, float64(u.Samples), nil, fmt.Sprintf(
				"JMeter running (%.0fs elapsed, %d samples, %.1f%% errors, %.1f req/s)",
				u.ElapsedSec, u.Samples, u.ErrorPct, u.CurrentRPS))
		}
	}
	res, err := runTestFn(&runner.RunOptions{
		Context:     ctx,
		TestFile:    jmxPath,
		JtlPath:     &jtlPath,
		ReportDir:   reportDir,
		LogPath:     &logPath,
		Properties:  props,
		TimeoutSec:  int(timeout),
		AllowedRoot: &workdir,
		HeapMb:      heap,
		OnProgress:  onProgress,
	})
	if err != nil {
		return nil, err
	}
	out := res.AsDict()
	out["ok"] = res.Returncode == 0 && !res.TimedOut
	return out, nil
}

// uniqueJtlPath builds a unique JTL filename: <stem>_<timestamp>_<rand8>.jtl.
// Phase 7 hardening: UUID suffix avoids collisions between same-second runs.
func uniqueJtlPath(jmxPath string) string {
	dir := filepath.Dir(jmxPath)
	base := stem(jmxPath)
	var b [4]byte
	rand.Read(b[:])
	return filepath.Join(dir, fmt.Sprintf("%s_%s_%s.jtl",
		base, time.Now().Format("20060102_150405"), hex.EncodeToString(b[:])))
}

func parseStringProperties(a map[string]any) (map[string]string, error) {
	pv, ok := a["properties"]
	if !ok || pv == nil {
		return nil, nil
	}
	m, ok := pv.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("properties phải là object.")
	}
	props := make(map[string]string, len(m))
	for k, v := range m {
		props[k] = pyStr(v)
	}
	return props, nil
}
